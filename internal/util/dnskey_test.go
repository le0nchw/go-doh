package util

import (
	"encoding/base64"
	"encoding/binary"
	"strings"
	"testing"
)

// mkQuery assembles a minimal DNS query with a single question.
func mkQuery(id uint16, name string, qtype uint16) []byte {
	m := make([]byte, 12)
	binary.BigEndian.PutUint16(m[0:2], id)
	binary.BigEndian.PutUint16(m[2:4], 0x0100) // RD=1
	binary.BigEndian.PutUint16(m[4:6], 1)      // QDCOUNT=1
	for _, label := range strings.Split(name, ".") {
		m = append(m, byte(len(label)))
		m = append(m, label...)
	}
	m = append(m, 0)
	m = append(m, byte(qtype>>8), byte(qtype))
	m = append(m, 0x00, 0x01) // QCLASS IN
	return m
}

func TestCacheKeyIgnoresTransactionID(t *testing.T) {
	a := CacheKey(mkQuery(0x1234, "example.com", 1))
	b := CacheKey(mkQuery(0xABCD, "example.com", 1))
	if a != b {
		t.Errorf("keys differ despite same name/type/class: %q vs %q", a, b)
	}
	// case differences in the name should also share a key
	c := CacheKey(mkQuery(0x1234, "EXAMPLE.COM", 1))
	if a != c {
		t.Errorf("case-only difference produced different key: %q vs %q", a, c)
	}
}

func TestCacheKeyDistinguishesQueries(t *testing.T) {
	base := CacheKey(mkQuery(1, "example.com", 1))
	if base == CacheKey(mkQuery(1, "example.org", 1)) {
		t.Error("different names share a key")
	}
	if base == CacheKey(mkQuery(1, "example.com", 28)) { // AAAA
		t.Error("different qtypes share a key")
	}
	m := mkQuery(1, "example.com", 1)
	m[len(m)-2] = 0x00 // QCLASS CH = 3
	m[len(m)-1] = 0x03
	if base == CacheKey(m) {
		t.Error("different qclasses share a key")
	}
}

func TestCacheKeyFallsBackForOddQuery(t *testing.T) {
	odd := []byte{1, 2, 3} // too short for a header
	if got := CacheKey(odd); got == "" {
		t.Error("fallback key empty")
	}
	if CacheKey(odd) != CacheKey(odd) {
		t.Error("fallback keys unstable")
	}
	zero := make([]byte, 12) // QDCOUNT = 0
	if got := CacheKey(zero); got == "" {
		t.Error("zero-question key empty")
	}
}

func TestRewriteCachedResponse(t *testing.T) {
	cached := mkQuery(0xBEEF, "Example.COM", 1) // stale ID and case
	query := mkQuery(0x1234, "example.com", 1)
	out := RewriteCachedResponse(cached, query)
	if out[0] != query[0] || out[1] != query[1] {
		t.Errorf("ID not rewritten: %x", out[:2])
	}
	// single-question messages: question occupies the tail
	if string(out[12:]) != string(query[12:]) {
		t.Errorf("question not rewritten:\n got %q\n want %q", out[12:], query[12:])
	}
	if cached[0] != 0xBE || cached[1] != 0xEF {
		t.Error("cached response was mutated")
	}
}

func TestRewriteResponseLengthMismatch(t *testing.T) {
	cached := mkQuery(0xBEEF, "a.com", 1)
	query := mkQuery(0x1234, "example.com", 1)
	out := RewriteCachedResponse(cached, query)
	if out[0] != query[0] || out[1] != query[1] {
		t.Errorf("ID not rewritten: %x", out[:2])
	}
	if string(out[12:]) != string(cached[12:]) {
		t.Error("question should be left untouched on length mismatch")
	}
}

func TestDecodeBase64URLVariants(t *testing.T) {
	in := []byte{0x12, 0x34, 0xff, 0x00, 0x2b, 0x2f, 0x3d}
	cases := map[string]string{
		"raw-url":    base64.RawURLEncoding.EncodeToString(in),
		"padded-url": base64.URLEncoding.EncodeToString(in),
		"std":        base64.StdEncoding.EncodeToString(in),
	}
	for name, enc := range cases {
		got, err := DecodeBase64URL(enc)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if string(got) != string(in) {
			t.Errorf("%s: mismatch got %v want %v", name, got, in)
		}
	}
	// a URL query parser delivers '+' as ' '; the decoder must restore it.
	plus := []byte{0xFB, 0x00}
	stdPlus := base64.StdEncoding.EncodeToString(plus) // "+wA="
	spacey := strings.ReplaceAll(stdPlus, "+", " ")
	got, err := DecodeBase64URL(spacey)
	if err != nil || string(got) != string(plus) {
		t.Errorf("space-as-plus: got %v err %v", got, err)
	}
	if _, err := DecodeBase64URL("!!!!"); err == nil {
		t.Error("expected error for garbage input")
	}
}
