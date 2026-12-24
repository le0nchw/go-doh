package resolver

import (
	"doh/internal/cache"
	"doh/internal/startup"
	"doh/internal/util"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"time"
)

var ErrTcFlag error = errors.New("TC")

var rs sync.Map

var connPool = sync.Pool{
	New: func() interface{} {
		conn, err := net.Dial("udp", *startup.Upstream)
		if err != nil {
			// ponytail: return a conn that fails on use instead of panicking
			// the caller (F8); SendUdpQuery already propagates the error.
			return &errConn{err: err}
		}
		return conn
	},
}

// errConn is a placeholder net.Conn used when the upstream can't be dialed.
type errConn struct{ err error }

func (c *errConn) Read(_ []byte) (int, error)         { return 0, c.err }
func (c *errConn) Write(_ []byte) (int, error)        { return 0, c.err }
func (c *errConn) Close() error                       { return nil }
func (c *errConn) LocalAddr() net.Addr                { return nil }
func (c *errConn) RemoteAddr() net.Addr               { return nil }
func (c *errConn) SetDeadline(_ time.Time) error      { return nil }
func (c *errConn) SetReadDeadline(_ time.Time) error  { return nil }
func (c *errConn) SetWriteDeadline(_ time.Time) error { return nil }

var bytes = sync.Pool{
	New: func() interface{} {
		// ponytail: size the UDP receive buffer to the maximum possible DNS
		// message (65535) so a legit UDP reply larger than the old 512-byte
		// buffer (DNSSEC, EDNS, large TXT, multi-record answers) is not
		// silently truncated to <=512 bytes (F3).
		return make([]byte, 65535)
	},
}

var tcpBytes = sync.Pool{
	New: func() interface{} {
		// ponytail: DNS-over-TCP frames are up to 65535 bytes (uint16 max);
		// size the buffer to the max so responseLength can never slice out of
		// range and panic (F4).
		return make([]byte, 65535)
	},
}

// tcpConns pools established TCP connections so -tcp mode can reuse one
// upstream connection instead of dialing per query. Idle conns may be closed
// by the upstream; SendTcpQuery retries once with a fresh dial on I/O error.
var tcpConns = sync.Pool{
	New: func() interface{} {
		timeout := time.Duration(*startup.Timeout) * time.Second
		conn, err := net.DialTimeout("tcp", *startup.Upstream, timeout)
		if err != nil {
			return &errConn{err: err}
		}
		return conn
	},
}

func init() {
	go func() {
		for range time.Tick(time.Minute) {
			rs.Range(func(k, v any) bool {
				r := v.(*Resolver)
				r.lock.Lock()
				expiry := r.Expiry
				r.lock.Unlock()
				if expiry.Before(startup.Now()) {
					rs.Delete(k)
				}
				return true
			})
		}
	}()
}

type Resolver struct {
	key    string
	lock   sync.Mutex
	Expiry time.Time
}

func New(key string) *Resolver {
	if val, ok := rs.Load(key); ok {
		return val.(*Resolver)
	}
	r := &Resolver{key: key}
	r.lock.Lock()
	r.Expiry = startup.Now().Add(time.Second * 10)
	r.lock.Unlock()
	rs.Store(key, r)
	return r
}

// Send the UDP DNS query to upstream DNS resolver.
// The caller has already checked the cache and singleflight dedupes
// concurrent misses, so there is no cache lookup here.
func (r *Resolver) SendUdpQuery(query []byte) ([]byte, error) {
	r.lock.Lock()
	defer r.lock.Unlock()

	conn := connPool.Get().(net.Conn)
	// ponytail: bound the upstream wait so a silent upstream can't hold
	// the resolver lock and this goroutine forever (DoS).
	timeout := time.Duration(*startup.Timeout) * time.Second
	conn.SetDeadline(time.Now().Add(timeout))
	defer func() {
		// clear the deadline so a pooled reuse doesn't inherit a stale one
		conn.SetDeadline(time.Time{})
		connPool.Put(conn)
	}()

	_, err := conn.Write(query)
	if err != nil {
		return nil, err
	}

	buffer := bytes.Get().([]byte)
	defer bytes.Put(buffer)
	n, err := conn.Read(buffer)
	if err != nil {
		return nil, err
	}

	// ponytail: copy out of the pooled buffer before returning/caching so the
	// backing array can be safely handed back to the pool (data-integrity fix).
	resp := make([]byte, n)
	copy(resp, buffer[:n])

	// Resend the query using TCP if TC flag is set
	if isTruncated(resp) {
		return nil, ErrTcFlag
	}
	// RCODE != 0 (e.g. SERVFAIL, REFUSED) is a valid reply, not a transport
	// error: forward it to the client instead of doubling the upstream cost
	// with a TCP retry.
	util.VLog("[reply] ", r.key, "rcode=", getRCode(resp))
	if util.ResponseMatchesQuery(query, resp) {
		cache.Set(r.key, resp, time.Second*time.Duration(*startup.Ttl))
	} else {
		util.VLog("[mismatch] ", r.key)
	}
	return resp, nil
}

// Send the TCP DNS query to upstream DNS resolver
func (r *Resolver) SendTcpQuery(query []byte) ([]byte, error) {
	r.lock.Lock()
	defer r.lock.Unlock()

	resp, err := r.tcpExchange(query, true)
	if err != nil {
		// The pooled conn may have been closed by the upstream while idle;
		// retry once with a fresh dial before failing the request.
		timeout := time.Duration(*startup.Timeout) * time.Second
		conn, derr := net.DialTimeout("tcp", *startup.Upstream, timeout)
		if derr != nil {
			return nil, err
		}
		return r.tcpExchangeConn(query, conn, false)
	}

	util.VLog("[tcp] ", r.key, "rcode=", getRCode(resp))
	if util.ResponseMatchesQuery(query, resp) {
		cache.Set(r.key, resp, time.Second*time.Duration(*startup.Ttl))
	} else {
		util.VLog("[mismatch] ", r.key)
	}
	return resp, nil
}

// tcpExchange runs one DNS query over a conn taken from the pool.
func (r *Resolver) tcpExchange(query []byte, pooled bool) ([]byte, error) {
	conn := tcpConns.Get().(net.Conn)
	return r.tcpExchangeConn(query, conn, pooled)
}

// tcpExchangeConn writes a length-prefixed query and reads the response.
// On success the conn is returned to the pool (or closed when not pooled);
// on error it is always closed.
func (r *Resolver) tcpExchangeConn(query []byte, conn net.Conn, pooled bool) (resp []byte, err error) {
	timeout := time.Duration(*startup.Timeout) * time.Second
	conn.SetDeadline(time.Now().Add(timeout))
	defer func() {
		if err != nil || !pooled {
			conn.Close()
			return
		}
		conn.SetDeadline(time.Time{})
		tcpConns.Put(conn)
	}()

	// length prefix + query in a single write
	buffer := tcpBytes.Get().([]byte)
	defer tcpBytes.Put(buffer)
	binary.BigEndian.PutUint16(buffer[:2], uint16(len(query)))
	copy(buffer[2:], query)
	_, err = conn.Write(buffer[:2+len(query)])
	if err != nil {
		return nil, err
	}

	// Read the length of the response
	var length [2]byte
	_, err = io.ReadFull(conn, length[:])
	if err != nil {
		return nil, err
	}
	responseLength := binary.BigEndian.Uint16(length[:])

	// Read the response
	n, err := io.ReadFull(conn, buffer[:responseLength])
	if err != nil {
		return nil, err
	}

	// ponytail: copy out of the pooled buffer before returning/caching so the
	// backing array can be safely handed back to the pool (data-integrity fix).
	resp = make([]byte, n)
	copy(resp, buffer[:n])
	return resp, nil
}

func isTruncated(resp []byte) bool {
	if len(resp) < 4 {
		return false
	}
	// ponytail: TC is bit 9 of the flags field = 0x02 in byte 2, not 0x04
	// (that's the AA flag). The old mask flagged every authoritative reply as
	// truncated and forced an unnecessary TCP fallback.
	return resp[2]&0x02 != 0
}

func getRCode(resp []byte) uint8 {
	if len(resp) < 4 {
		return 0
	}
	// ponytail: RCODE is the low nibble of byte 3 (0x0F), not the high nibble.
	// The high nibble holds RA/Z/NS/CD flags; a normal reply sets RA=1 (0x80),
	// which the old high-nibble read misread as RCODE=8 and rejected every
	// successful query as "RC".
	return resp[3] & 0x0F
}
