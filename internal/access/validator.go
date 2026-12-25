// Modified from Orange-County-AI/herdr-mcp in this fork. See "What this fork adds" in README.md.

package access

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	assertionHeader = "Cf-Access-Jwt-Assertion"
	maxJWKSBytes    = 1 << 20
	keyCacheTTL     = time.Hour
	// Access rotates its signing keys every few weeks and keeps publishing the
	// previous one for days, so known keys stay good through a certs outage.
	keyMaxAge     = 24 * time.Hour
	keyRetryAfter = time.Minute
)

// errKeysUnavailable marks an assertion that could not be checked, as opposed
// to one that was checked and is invalid.
var errKeysUnavailable = errors.New("Access signing keys unavailable")

// Validator verifies the signed identity assertion Cloudflare Access forwards.
type Validator struct {
	issuer   string
	audience string
	certsURL string
	client   *http.Client

	// restrictEmails is the switch, separate from the map, so that an empty
	// list can never read as "everyone may in".
	restrictEmails bool
	allowedEmails  map[string]bool
	// allowedServiceTokens holds Access service token client IDs. They only
	// count for an assertion without an email.
	allowedServiceTokens map[string]bool

	mu      sync.Mutex
	keys    map[string]*rsa.PublicKey
	fetched time.Time
	expires time.Time
}

// accessClaims adds the identity claims Access sets: the email for a signed-in
// user, the client ID as common name for a service token.
type accessClaims struct {
	jwt.RegisteredClaims
	Email      string `json:"email"`
	CommonName string `json:"common_name"`
}

type jwksDocument struct {
	Keys []jwk `json:"keys"`
}

type jwk struct {
	KeyType string `json:"kty"`
	KeyID   string `json:"kid"`
	Use     string `json:"use"`
	N       string `json:"n"`
	E       string `json:"e"`
}

// NewValidator creates a validator for one Access application audience.
func NewValidator(teamDomain, audience string) (*Validator, error) {
	teamDomain = strings.TrimSpace(teamDomain)
	audience = strings.TrimSpace(audience)
	if teamDomain == "" || audience == "" {
		return nil, fmt.Errorf("Cloudflare Access team domain and audience are both required")
	}
	if !strings.Contains(teamDomain, "://") {
		teamDomain = "https://" + teamDomain
	}
	parsed, err := url.Parse(teamDomain)
	if err != nil || parsed.Host == "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, fmt.Errorf("invalid Cloudflare Access team domain %q", teamDomain)
	}
	if parsed.Scheme != "https" && !isLoopback(parsed.Hostname()) {
		return nil, fmt.Errorf("Cloudflare Access team domain must use https")
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	issuer := strings.TrimRight(parsed.String(), "/")
	return &Validator{
		issuer:   issuer,
		audience: audience,
		certsURL: issuer + "/cdn-cgi/access/certs",
		client:   &http.Client{Timeout: 5 * time.Second},
		keys:     make(map[string]*rsa.PublicKey),
	}, nil
}

// RestrictEmails additionally requires the assertion's email claim to be one
// of emails. Comparison ignores case and surrounding space.
func (v *Validator) RestrictEmails(emails []string) error {
	allowed := make(map[string]bool, len(emails))
	for _, email := range emails {
		if email = normalizeEmail(email); email != "" {
			allowed[email] = true
		}
	}
	if len(allowed) == 0 {
		return fmt.Errorf("the Cloudflare Access email allow-list is empty")
	}
	v.restrictEmails = true
	v.allowedEmails = allowed
	return nil
}

// AllowServiceTokens additionally admits the Access service tokens with these
// client IDs, which carry no email. Without an email allow-list every identity
// passes anyway, so the list would only look like a restriction.
func (v *Validator) AllowServiceTokens(clientIDs []string) error {
	if !v.restrictEmails {
		return fmt.Errorf("the Cloudflare Access service token allow-list requires an email allow-list")
	}
	allowed := make(map[string]bool, len(clientIDs))
	for _, id := range clientIDs {
		if id = strings.TrimSpace(id); id != "" {
			allowed[id] = true
		}
	}
	if len(allowed) == 0 {
		return fmt.Errorf("the Cloudflare Access service token allow-list is empty")
	}
	v.allowedServiceTokens = allowed
	return nil
}

func normalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// Middleware requires a valid Access assertion on every wrapped request.
func (v *Validator) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertion := strings.TrimSpace(r.Header.Get(assertionHeader))
		if assertion == "" {
			http.Error(w, "missing Cloudflare Access assertion", http.StatusUnauthorized)
			return
		}
		if err := v.Validate(r.Context(), assertion); err != nil {
			if v.restrictEmails {
				// The reason only; the assertion is a bearer credential.
				log.Printf("access: rejected assertion: %v", err)
			}
			if errors.Is(err, errKeysUnavailable) {
				// A 401 would tell the client to sign in again.
				w.Header().Set("Retry-After", "60")
				http.Error(w, "cannot verify the Cloudflare Access assertion right now", http.StatusServiceUnavailable)
				return
			}
			http.Error(w, "invalid Cloudflare Access assertion", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Validate checks signature, issuer, audience, registered time claims and, when
// restricted, the email claim.
func (v *Validator) Validate(ctx context.Context, assertion string) error {
	claims := &accessClaims{}
	token, err := jwt.ParseWithClaims(assertion, claims, func(token *jwt.Token) (any, error) {
		if token.Method.Alg() != jwt.SigningMethodRS256.Alg() {
			return nil, fmt.Errorf("unexpected signing algorithm %q", token.Method.Alg())
		}
		keyID, ok := token.Header["kid"].(string)
		if !ok || keyID == "" {
			return nil, fmt.Errorf("token has no key id")
		}
		return v.key(ctx, keyID)
	},
		jwt.WithAudience(v.audience),
		jwt.WithIssuer(v.issuer),
		jwt.WithExpirationRequired(),
		jwt.WithLeeway(30*time.Second),
		jwt.WithValidMethods([]string{jwt.SigningMethodRS256.Alg()}),
	)
	if err != nil {
		return fmt.Errorf("verify Access JWT: %w", err)
	}
	if !token.Valid {
		return fmt.Errorf("verify Access JWT: token is invalid")
	}
	if v.restrictEmails {
		email := normalizeEmail(claims.Email)
		if email == "" {
			if v.allowedServiceTokens[claims.CommonName] {
				return nil
			}
			return fmt.Errorf("email claim missing")
		}
		if !v.allowedEmails[email] {
			return fmt.Errorf("email claim not in the allow-list")
		}
	}
	return nil
}

func (v *Validator) key(ctx context.Context, keyID string) (*rsa.PublicKey, error) {
	v.mu.Lock()
	defer v.mu.Unlock()

	known := v.keys[keyID]
	if known != nil && time.Now().Before(v.expires) {
		return known, nil
	}
	if err := v.refreshLocked(ctx); err != nil {
		if known != nil && time.Since(v.fetched) < keyMaxAge {
			log.Printf("access: keeping the known signing keys: %v", err)
			v.expires = time.Now().Add(keyRetryAfter)
			return known, nil
		}
		return nil, fmt.Errorf("%w: %w", errKeysUnavailable, err)
	}
	if key := v.keys[keyID]; key != nil {
		return key, nil
	}
	return nil, fmt.Errorf("Access signing key %q is not published", keyID)
}

func (v *Validator) refreshLocked(ctx context.Context) error {
	// The keys are shared, so a caller that gives up must not look like an
	// outage. The client's own timeout bounds the fetch.
	request, err := http.NewRequestWithContext(context.WithoutCancel(ctx), http.MethodGet, v.certsURL, nil)
	if err != nil {
		return fmt.Errorf("build Access certs request: %w", err)
	}
	response, err := v.client.Do(request)
	if err != nil {
		return fmt.Errorf("fetch Access certs: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		return fmt.Errorf("fetch Access certs: HTTP %d", response.StatusCode)
	}
	var document jwksDocument
	decoder := json.NewDecoder(io.LimitReader(response.Body, maxJWKSBytes+1))
	if err := decoder.Decode(&document); err != nil {
		return fmt.Errorf("decode Access certs: %w", err)
	}
	keys := make(map[string]*rsa.PublicKey, len(document.Keys))
	for _, encoded := range document.Keys {
		if encoded.KeyType != "RSA" || encoded.KeyID == "" {
			continue
		}
		key, err := rsaKey(encoded)
		if err != nil {
			return fmt.Errorf("decode Access signing key %q: %w", encoded.KeyID, err)
		}
		keys[encoded.KeyID] = key
	}
	if len(keys) == 0 {
		return fmt.Errorf("Access certs document contains no RSA signing keys")
	}
	v.keys = keys
	v.fetched = time.Now()
	v.expires = v.fetched.Add(keyCacheTTL)
	return nil
}

func rsaKey(encoded jwk) (*rsa.PublicKey, error) {
	modulus, err := base64.RawURLEncoding.DecodeString(encoded.N)
	if err != nil || len(modulus) == 0 {
		return nil, fmt.Errorf("invalid modulus")
	}
	exponentBytes, err := base64.RawURLEncoding.DecodeString(encoded.E)
	if err != nil || len(exponentBytes) == 0 || len(exponentBytes) > 4 {
		return nil, fmt.Errorf("invalid exponent")
	}
	exponent := 0
	for _, value := range exponentBytes {
		exponent = exponent<<8 | int(value)
	}
	if exponent < 3 || exponent%2 == 0 {
		return nil, fmt.Errorf("invalid exponent %d", exponent)
	}
	return &rsa.PublicKey{N: new(big.Int).SetBytes(modulus), E: exponent}, nil
}

func isLoopback(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}
