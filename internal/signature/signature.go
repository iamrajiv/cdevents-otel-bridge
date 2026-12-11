/*
Package signature computes and verifies HMAC-SHA256 request signatures in
the "sha256=<hex>" format used by GitHub and adopted by the bridge for its
own generic webhook scheme and for outbound sink deliveries.

Sign produces the header value for a body; Verify checks a presented value
in constant time and accepts it with or without the "sha256=" prefix and in
either hex case.
*/
package signature

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

const prefix = "sha256="

func Sign(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return prefix + hex.EncodeToString(mac.Sum(nil))
}

func Verify(presented, secret string, body []byte) bool {
	presented = strings.TrimSpace(presented)
	if presented == "" {
		return false
	}
	presented = strings.TrimPrefix(strings.ToLower(presented), prefix)
	expected, err := hex.DecodeString(presented)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(mac.Sum(nil), expected)
}
