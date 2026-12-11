/*
Tests for the HMAC-SHA256 signature helpers: a signed body verifies, prefix
and case variations are accepted, and tampered bodies, wrong secrets and
malformed values are rejected.
*/
package signature

import (
	"strings"
	"testing"
)

func TestSignAndVerify(t *testing.T) {
	body := []byte(`{"hello":"world"}`)
	sig := Sign("secret", body)
	if !strings.HasPrefix(sig, "sha256=") {
		t.Fatalf("signature should carry the sha256= prefix: %s", sig)
	}
	if !Verify(sig, "secret", body) {
		t.Fatal("signature should verify")
	}
	if !Verify(strings.TrimPrefix(sig, "sha256="), "secret", body) {
		t.Fatal("bare hex signature should verify")
	}
	if !Verify(strings.ToUpper(sig), "secret", body) {
		t.Fatal("upper-case signature should verify")
	}
	if Verify(sig, "other", body) {
		t.Fatal("wrong secret should not verify")
	}
	if Verify(sig, "secret", []byte(`{"hello":"there"}`)) {
		t.Fatal("tampered body should not verify")
	}
	if Verify("", "secret", body) || Verify("sha256=zz", "secret", body) {
		t.Fatal("empty or malformed signatures should not verify")
	}
}
