package handler

import (
	"bytes"
	"doh/internal/cache"
	"doh/internal/resolver"
	"doh/internal/startup"
	"doh/internal/util"
	"io"
	"log"
	"net/http"
	"sync"

	"golang.org/x/sync/singleflight"
)

var buffers = sync.Pool{
	New: func() interface{} {
		return &bytes.Buffer{}
	},
}

// flight dedupes concurrent upstream queries for the same DNS name, so a
// burst of cache misses doesn't stampede the upstream server.
var flight singleflight.Group

func HandleRequest(w http.ResponseWriter, r *http.Request) {
	// Extract the DNS query from the request
	var dnsQuery []byte
	if r.Method == http.MethodGet {
		dnsQuery = extractDNSQueryFromGET(r)
	} else if r.Method == http.MethodPost {
		dnsQuery = extractDNSQueryFromPOST(w, r)
	} else {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Make sure a DNS query is provided
	if dnsQuery == nil {
		http.Error(w, "No DNS query provided", http.StatusBadRequest)
		return
	}

	validator := util.NewDNSRequestValidator(dnsQuery)
	if err := validator.Validate(); err != nil {
		http.Error(w, "DNS query malformed", http.StatusBadRequest)
		log.Println("DNS query malformed:", err)
		return
	}

	cacheKey := util.CacheKey(dnsQuery)
	if res, ok := cache.Get(cacheKey); ok {
		util.VLog("[hit] ", cacheKey)
		forwardDNSResponse(w, dnsQuery, res)
		return
	}

	// singleflight: concurrent misses for the same name share one upstream query
	v, err, _ := flight.Do(cacheKey, func() (any, error) {
		return queryUpstream(dnsQuery, cacheKey)
	})
	if err != nil {
		http.Error(w, "Failed to send DNS query", http.StatusInternalServerError)
		log.Println("Failed to send DNS query:", cacheKey, err)
		return
	}

	// Forward the DNS response to the client
	forwardDNSResponse(w, dnsQuery, v.([]byte))
}

// queryUpstream performs the upstream DNS query, falling back to TCP when the
// UDP reply has the TC flag set.
func queryUpstream(dnsQuery []byte, cacheKey string) ([]byte, error) {
	res := resolver.New(cacheKey)
	if *startup.Tcp {
		return res.SendTcpQuery(dnsQuery)
	}
	response, err := res.SendUdpQuery(dnsQuery)
	if err == resolver.ErrTcFlag {
		log.Println("[tc] ", cacheKey)
		return res.SendTcpQuery(dnsQuery)
	}
	return response, err
}

// Extract the DNS query from the GET request
func extractDNSQueryFromGET(r *http.Request) []byte {
	dnsParam := r.URL.Query().Get("dns")
	if dnsParam != "" {
		dnsQuery, err := util.DecodeBase64URL(dnsParam)
		if err == nil {
			return dnsQuery
		}
	}
	return nil
}

// Extract the DNS query from the POST request
func extractDNSQueryFromPOST(w http.ResponseWriter, r *http.Request) []byte {
	// ponytail: DNS messages are <=65535 bytes over TCP; cap the body to
	// prevent unbounded memory growth (memory-exhaustion DoS).
	buffer := buffers.Get().(*bytes.Buffer)
	defer func() {
		buffer.Reset()
		buffers.Put(buffer)
	}()
	_, err := io.Copy(buffer, http.MaxBytesReader(w, r.Body, 65535))
	if err != nil {
		return nil
	}
	// ponytail: hand back a copy so the pooled buffer can be reset and reused
	// without clobbering a concurrent request's query (pool-corruption fix).
	return bytes.Clone(buffer.Bytes())
}

// Forward the DNS response to the client
func forwardDNSResponse(w http.ResponseWriter, dnsQuery, response []byte) {
	w.Header().Set("Content-Type", "application/dns-message")
	// Cache entries are keyed by the question, so a hit can carry another
	// client's transaction ID; rewriting keeps the answer matched to this
	// request. Fresh responses are rewritten into an identical copy.
	if out := util.RewriteCachedResponse(response, dnsQuery); len(out) > 0 {
		response = out
	}
	_, err := w.Write(response)
	if err != nil {
		log.Println("Failed to forward DNS response:", err)
	}
}
