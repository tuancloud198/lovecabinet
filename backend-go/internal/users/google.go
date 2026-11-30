package users

import (
	"bytes"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Google sign-in: google.oauth2.id_token.verify_oauth2_token, without the library. Google's signing
// certificates (the same v1 endpoint the library uses) are cached for their Cache-Control max-age; the
// library fetched them on every sign-in, so an unknown key id triggers a fresh fetch to keep picking up
// rotated keys immediately.

const (
	googleCertsURL = "https://www.googleapis.com/oauth2/v1/certs"
	// Tolerate small clock differences between this server and Google (the library default is 0s, so a
	// server a few seconds behind rejects fresh tokens as "used too early").
	googleClockSkew = 60
)

var googleIssuers = []string{"accounts.google.com", "https://accounts.google.com"}

// errTransport is google.auth.exceptions.TransportError: the certificates couldn't be fetched (503).
type errTransport struct{ err error }

func (e errTransport) Error() string { return "google certs: " + e.err.Error() }

// errRejected is the library's ValueError: the token is not valid (400).
type errRejected struct{ msg string }

func (e errRejected) Error() string { return e.msg }

func rejected(format string, args ...any) error { return errRejected{fmt.Sprintf(format, args...)} }

// CertSource provides Google's public keys by key id.
type CertSource interface {
	Keys(kid string) (map[string]*rsa.PublicKey, error)
}

// GoogleCerts fetches and caches Google's certificates. HTTPS_PROXY is honoured (Go's default transport).
type GoogleCerts struct {
	URL    string
	Client *http.Client

	mu      sync.Mutex
	keys    map[string]*rsa.PublicKey
	expires time.Time
	fetched time.Time
}

var defaultCerts = &GoogleCerts{URL: googleCertsURL, Client: &http.Client{Timeout: 10 * time.Second}}

// Keys returns the current keys (fetching when the cache is stale, or when `kid` is unknown and the last
// fetch is more than a minute old).
func (g *GoogleCerts) Keys(kid string) (map[string]*rsa.PublicKey, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	fresh := g.keys != nil && now.Before(g.expires)
	if fresh && kid != "" && g.keys[kid] == nil && now.Sub(g.fetched) > time.Minute {
		fresh = false
	}
	if fresh {
		return g.keys, nil
	}
	keys, maxAge, err := g.fetch()
	if err != nil {
		return nil, err
	}
	g.keys, g.fetched, g.expires = keys, now, now.Add(maxAge)
	return keys, nil
}

func (g *GoogleCerts) fetch() (map[string]*rsa.PublicKey, time.Duration, error) {
	resp, err := g.Client.Get(g.URL)
	if err != nil {
		return nil, 0, errTransport{err}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, 0, errTransport{err}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, 0, errTransport{fmt.Errorf("could not fetch certificates at %s (%d)", g.URL, resp.StatusCode)}
	}
	var certs map[string]string
	if err := json.Unmarshal(body, &certs); err != nil {
		return nil, 0, rejected("bad certificates response: %v", err) // json ValueError in the library
	}
	keys := map[string]*rsa.PublicKey{}
	for kid, certPEM := range certs {
		if key := parseRSACert(certPEM); key != nil {
			keys[kid] = key
		}
	}
	return keys, maxAge(resp.Header.Get("Cache-Control")), nil
}

func parseRSACert(certPEM string) *rsa.PublicKey {
	block, _ := pem.Decode([]byte(certPEM))
	if block == nil {
		return nil
	}
	if cert, err := x509.ParseCertificate(block.Bytes); err == nil {
		if k, ok := cert.PublicKey.(*rsa.PublicKey); ok {
			return k
		}
		return nil
	}
	if k, err := x509.ParsePKIXPublicKey(block.Bytes); err == nil {
		if rk, ok := k.(*rsa.PublicKey); ok {
			return rk
		}
	}
	return nil
}

func maxAge(cacheControl string) time.Duration {
	for _, part := range strings.Split(cacheControl, ",") {
		part = strings.TrimSpace(part)
		if v, ok := strings.CutPrefix(part, "max-age="); ok {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				return time.Duration(n) * time.Second
			}
		}
	}
	return time.Hour
}

func b64urlDecode(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

func decodeSegment(s string) (map[string]any, error) {
	raw, err := b64urlDecode(s)
	if err != nil {
		return nil, rejected("Can't parse segment: %v", err)
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil, rejected("Can't parse segment: %v", err)
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, rejected("Segment should be a JSON object")
	}
	return m, nil
}

func number(v any) (float64, error) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, fmt.Errorf("claim is not a number: %v", v) // TypeError in the library: a server error
	}
	return n.Float64()
}

// VerifyIDToken is verify_oauth2_token(token, request, audience, clock_skew_in_seconds=60): the
// certificates are fetched first (errTransport), then the token's segments, RS256 signature, iat/exp and aud
// are checked (errRejected). A wrong issuer is GoogleAuthError in the library, which nothing catches (a
// server error), so it's a plain error here too.
func VerifyIDToken(token string, audience string, certs CertSource, now time.Time) (map[string]any, error) {
	parts := strings.Split(token, ".")
	kidHint := ""
	if len(parts) == 3 {
		if h, err := decodeSegment(parts[0]); err == nil {
			kidHint, _ = h["kid"].(string)
		}
	}
	keys, err := certs.Keys(kidHint)
	if err != nil {
		return nil, err
	}
	if len(parts) != 3 {
		return nil, rejected("Wrong number of segments in token")
	}
	signature, err := b64urlDecode(parts[2])
	if err != nil {
		return nil, rejected("Incorrect padding")
	}
	header, err := decodeSegment(parts[0])
	if err != nil {
		return nil, err
	}
	payload, err := decodeSegment(parts[1])
	if err != nil {
		return nil, err
	}
	if alg, _ := header["alg"].(string); alg != "RS256" {
		return nil, rejected("Unsupported signature algorithm %v", header["alg"])
	}
	var candidates []*rsa.PublicKey
	if kid := header["kid"]; kid != nil && kid != "" && kid != false {
		kidStr, _ := kid.(string)
		k := keys[kidStr]
		if k == nil {
			return nil, rejected("Certificate for key id %v not found.", kid)
		}
		candidates = []*rsa.PublicKey{k}
	} else {
		for _, k := range keys {
			candidates = append(candidates, k)
		}
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	valid := false
	for _, k := range candidates {
		if rsa.VerifyPKCS1v15(k, crypto.SHA256, digest[:], signature) == nil {
			valid = true
			break
		}
	}
	if !valid {
		return nil, rejected("Could not verify token signature.")
	}
	for _, claim := range []string{"iat", "exp"} {
		if _, ok := payload[claim]; !ok {
			return nil, rejected("Token does not contain required claim %s", claim)
		}
	}
	secs := float64(now.Unix())
	iat, err := number(payload["iat"])
	if err != nil {
		return nil, err
	}
	if secs < iat-googleClockSkew {
		return nil, rejected("Token used too early, %v < %v", secs, iat)
	}
	exp, err := number(payload["exp"])
	if err != nil {
		return nil, err
	}
	if exp+googleClockSkew < secs || math.IsNaN(exp) {
		return nil, rejected("Token expired, %v < %v", exp+googleClockSkew, secs)
	}
	if aud, ok := payload["aud"].(string); !ok || aud != audience {
		return nil, rejected("Token has wrong audience %v, expected one of [%s]", payload["aud"], audience)
	}
	iss, ok := payload["iss"]
	if !ok {
		return nil, errors.New("google token without iss") // KeyError in the library
	}
	issStr, _ := iss.(string)
	for _, allowed := range googleIssuers {
		if issStr == allowed {
			return payload, nil
		}
	}
	return nil, fmt.Errorf("wrong issuer %v", iss)
}

// truthy is Python's bool() for a JSON value.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case json.Number:
		f, err := x.Float64()
		return err != nil || f != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}
