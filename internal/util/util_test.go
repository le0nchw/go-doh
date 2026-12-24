package util

import "testing"

// TestEncodingRoundTrip validates F12: Encode/Decode use a consistent,
// URL-safe encoding and round-trip.
func TestEncodingRoundTrip(t *testing.T) {
	in := []byte{0x12, 0x34, 0xff, 0x00, 0x2b, 0x2f, 0x3d}
	enc, err := EncodeBase64URL(in)
	if err != nil {
		t.Fatalf("EncodeBase64URL: %v", err)
	}
	// URL-safe encoding must not contain +, /, or =.
	for _, r := range enc {
		if r == '+' || r == '/' || r == '=' {
			t.Fatalf("encoding is not URL-safe: %q", enc)
		}
	}
	out, err := DecodeBase64URL(enc)
	if err != nil {
		t.Fatalf("DecodeBase64URL: %v", err)
	}
	if string(out) != string(in) {
		t.Fatalf("round-trip mismatch: got %v want %v", out, in)
	}
}
