package util

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strings"
)

// CacheKey returns a stable cache key for a DNS query. When the message is a
// well-formed single-question query, the key is the case-folded QNAME, QTYPE
// and QCLASS ("name/type/class"), so repeated lookups of the same name share
// one cache entry even though every client picks a random transaction ID.
// Messages that don't parse as a single question fall back to the base64 of
// the whole message, preserving per-message uniqueness.
func CacheKey(query []byte) string {
	if key, ok := questionKey(query); ok {
		return key
	}
	s, _ := EncodeBase64URL(query)
	return s
}

// questionKey parses a DNS query's single question section and returns its
// normalized key. It reports false for anything it can't parse unambiguously.
func questionKey(query []byte) (string, bool) {
	if len(query) < 12 || binary.BigEndian.Uint16(query[4:6]) != 1 {
		return "", false
	}
	off := 12
	var name strings.Builder
	for {
		if off >= len(query) {
			return "", false
		}
		labelLen := int(query[off])
		if labelLen&0xC0 != 0 { // compression pointer in the question name
			return "", false
		}
		off++
		if labelLen == 0 {
			break
		}
		if off+labelLen > len(query) {
			return "", false
		}
		if name.Len() > 0 {
			name.WriteByte('.')
		}
		name.Write(query[off : off+labelLen])
		off += labelLen
	}
	if off+4 > len(query) {
		return "", false
	}
	qtype := binary.BigEndian.Uint16(query[off : off+2])
	qclass := binary.BigEndian.Uint16(query[off+2 : off+4])
	return fmt.Sprintf("%s/%d/%d", strings.ToLower(name.String()), qtype, qclass), true
}

// RewriteCachedResponse adapts a cached DNS response for a new query: the
// transaction ID and question section are taken from query so a cached answer
// can be served to a different client transaction. The cached response is not
// modified; when it already matches the query (the common fresh-response case)
// it is returned as-is, otherwise a rewritten copy is returned. When the
// question sections cannot be located or differ in length, only the ID is
// rewritten.
func RewriteCachedResponse(cached, query []byte) []byte {
	if len(cached) >= 2 && len(query) >= 2 &&
		cached[0] == query[0] && cached[1] == query[1] {
		qEnd, ok1 := questionEnd(query)
		rEnd, ok2 := questionEnd(cached)
		if ok1 && ok2 && qEnd == rEnd &&
			qEnd > 12 && bytes.Equal(cached[12:qEnd], query[12:qEnd]) {
			return cached
		}
	}
	out := make([]byte, len(cached))
	copy(out, cached)
	if len(out) >= 2 && len(query) >= 2 {
		out[0], out[1] = query[0], query[1]
	}
	qEnd, ok1 := questionEnd(query)
	rEnd, ok2 := questionEnd(cached)
	if ok1 && ok2 && qEnd == rEnd {
		copy(out[12:qEnd], query[12:qEnd])
	}
	return out
}

// questionEnd returns the offset just past the first question section
// (QNAME + QTYPE + QCLASS) of a DNS message, or false if it can't be located.
func questionEnd(msg []byte) (int, bool) {
	if len(msg) < 12 || binary.BigEndian.Uint16(msg[4:6]) == 0 {
		return 0, false
	}
	off := 12
	for {
		if off >= len(msg) {
			return 0, false
		}
		labelLen := int(msg[off])
		if labelLen&0xC0 != 0 { // compression pointer
			return 0, false
		}
		off++
		if labelLen == 0 {
			break
		}
		if off+labelLen > len(msg) {
			return 0, false
		}
		off += labelLen
	}
	if off+4 > len(msg) {
		return 0, false
	}
	return off + 4, true
}
