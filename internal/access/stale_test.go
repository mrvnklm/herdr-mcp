package access

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// outageFixture serves the signing key until down is set.
type outageFixture struct {
	*emailFixture
	down    bool
	fetches int
}

func newOutageFixture(t *testing.T) *outageFixture {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	fixture := &outageFixture{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fixture.fetches++
		if fixture.down {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(jwksDocument{Keys: []jwk{{
			KeyType: "RSA",
			KeyID:   "key-1",
			N:       base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			E:       base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	t.Cleanup(server.Close)
	validator, err := NewValidator(server.URL, "aud")
	if err != nil {
		t.Fatal(err)
	}
	fixture.emailFixture = &emailFixture{key: key, issuer: server.URL, validator: validator}
	return fixture
}

func (f *outageFixture) status(assertion string) int {
	handler := f.validator.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	request := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	request.Header.Set(assertionHeader, assertion)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response.Code
}

func TestKnownKeysOutliveACertsOutage(t *testing.T) {
	fixture := newOutageFixture(t)
	valid := fixture.sign(t, fixture.key, "")
	if got := fixture.status(valid); got != http.StatusNoContent {
		t.Fatalf("status before the outage = %d", got)
	}

	fixture.down = true
	fixture.validator.expires = time.Now().Add(-time.Second)
	fixture.fetches = 0
	for range 3 {
		if got := fixture.status(valid); got != http.StatusNoContent {
			t.Fatalf("status during the outage = %d", got)
		}
	}
	if fixture.fetches != 1 {
		t.Fatalf("%d fetches for three requests, want one until the retry is due", fixture.fetches)
	}

	forger, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	if got := fixture.status(fixture.sign(t, forger, "")); got != http.StatusUnauthorized {
		t.Fatalf("forged assertion during the outage = %d", got)
	}

	fixture.down = false
	fixture.validator.expires = time.Now().Add(-time.Second)
	if got := fixture.status(valid); got != http.StatusNoContent || time.Until(fixture.validator.expires) < keyCacheTTL/2 {
		t.Fatalf("status = %d, keys not renewed after the outage", got)
	}
}

func TestACancelledRequestIsNotAnOutage(t *testing.T) {
	fixture := newOutageFixture(t)
	valid := fixture.sign(t, fixture.key, "")
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := fixture.validator.Validate(cancelled, valid); err != nil {
		t.Fatalf("first fetch died with its caller: %v", err)
	}
	fixture.validator.expires = time.Now().Add(-time.Second)
	if err := fixture.validator.Validate(cancelled, valid); err != nil {
		t.Fatal(err)
	}
	if time.Until(fixture.validator.expires) < keyCacheTTL/2 {
		t.Fatal("a cancelled request kept the old keys instead of renewing them")
	}
}

func TestMissingKeysAreNotTheClientsFault(t *testing.T) {
	fixture := newOutageFixture(t)
	valid := fixture.sign(t, fixture.key, "")

	fixture.down = true
	if got := fixture.status(valid); got != http.StatusServiceUnavailable {
		t.Fatalf("no keys yet: status = %d, want 503", got)
	}

	fixture.down = false
	if got := fixture.status(valid); got != http.StatusNoContent {
		t.Fatalf("status after recovery = %d", got)
	}

	fixture.down = true
	fixture.validator.expires = time.Now().Add(-time.Second)
	fixture.validator.fetched = time.Now().Add(-keyMaxAge - time.Second)
	if err := fixture.validator.Validate(context.Background(), valid); !errors.Is(err, errKeysUnavailable) {
		t.Fatalf("keys past their maximum age: err = %v", err)
	}
}
