package util

import (
	"doh/internal/startup"
	"encoding/base64"
	"errors"
	"log"
	"strings"
)

// DecodeBase64URL decodes the ?dns= parameter. RFC 8484 specifies unpadded
// base64url, but clients vary: also accept padded base64url and the standard
// alphabet ('+' arrives as ' ' after query parsing, so restore it first).
func DecodeBase64URL(data string) ([]byte, error) {
	if b, err := base64.RawURLEncoding.DecodeString(data); err == nil {
		return b, nil
	}
	if b, err := base64.URLEncoding.DecodeString(data); err == nil {
		return b, nil
	}
	std := strings.ReplaceAll(data, " ", "+")
	if b, err := base64.StdEncoding.DecodeString(std); err == nil {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(std); err == nil {
		return b, nil
	}
	return nil, errors.New("invalid base64url")
}

func EncodeBase64URL(data []byte) (string, error) {
	// ponytail: use RawURLEncoding to match DecodeBase64URL; it's URL-safe
	// (no +//=) so it round-trips cleanly in a ?dns= query param (F12).
	return base64.RawURLEncoding.EncodeToString(data), nil
}

func VLog(v ...any) {
	if *startup.Verbose {
		log.Println(v...)
	}
}
