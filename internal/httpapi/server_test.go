package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/untamedbilal/metra/internal/auth"
	"github.com/untamedbilal/metra/internal/platform/validate"
)

// Unit tests: routing, middleware, and the error shape, with a fake auth
// service. The real database is covered in integration_test.go.

const validKey = "mtr_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

type fakeAuth struct {
	principal auth.Principal
	listErr   error
	panicList bool
}

func (f *fakeAuth) Authenticate(_ context.Context, plain string) (auth.Principal, error) {
	if plain != validKey {
		return auth.Principal{}, auth.ErrUnauthenticated
	}
	return f.principal, nil
}

func (f *fakeAuth) CreateKey(_ context.Context, tenantID uuid.UUID, name string) (auth.NewKey, error) {
	if name == "" {
		return auth.NewKey{}, validate.Errorf("name", "required")
	}
	return auth.NewKey{APIKey: auth.APIKey{ID: uuid.New(), TenantID: tenantID, Name: name}, Plain: "mtr_new"}, nil
}

func (f *fakeAuth) ListKeys(context.Context, uuid.UUID) ([]auth.APIKey, error) {
	if f.panicList {
		panic("boom")
	}
	return nil, f.listErr
}

func (f *fakeAuth) RevokeKey(context.Context, uuid.UUID, uuid.UUID) (auth.APIKey, error) {
	return auth.APIKey{}, auth.ErrNotFound
}

type fakePinger struct{ err error }

func (p fakePinger) Ping(context.Context) error { return p.err }

func newTestHandler(a *fakeAuth, ping error) http.Handler {
	return NewHandler(Deps{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Auth:   a,
		DB:     fakePinger{err: ping},
	})
}

func do(t *testing.T, h http.Handler, method, path, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(context.Background(), method, path, strings.NewReader(body))
	if key != "" {
		req.Header.Set("Authorization", key)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// assertError checks the standard error shape from section 11.
func assertError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	assert.Equal(t, status, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	var body map[string]map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Contains(t, body, "error")
	assert.Equal(t, code, body["error"]["code"])
	assert.NotEmpty(t, body["error"]["message"])
	assert.IsType(t, map[string]any{}, body["error"]["details"], "details must be an object")
}

func TestHealthzNeedsNoKey(t *testing.T) {
	rec := do(t, newTestHandler(&fakeAuth{}, nil), http.MethodGet, "/healthz", "", "")
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"status":"ok"}`, rec.Body.String())
}

func TestHealthzIgnoresDatabase(t *testing.T) {
	rec := do(t, newTestHandler(&fakeAuth{}, errors.New("down")), http.MethodGet, "/healthz", "", "")
	assert.Equal(t, http.StatusOK, rec.Code)
}

func TestReadyz(t *testing.T) {
	rec := do(t, newTestHandler(&fakeAuth{}, nil), http.MethodGet, "/readyz", "", "")
	assert.Equal(t, http.StatusOK, rec.Code)

	rec = do(t, newTestHandler(&fakeAuth{}, errors.New("down")), http.MethodGet, "/readyz", "", "")
	assertError(t, rec, http.StatusServiceUnavailable, codeUnavailable)
}

// Phase 0 acceptance: a request without a valid key returns 401.
func TestV1RequiresValidKey(t *testing.T) {
	h := newTestHandler(&fakeAuth{}, nil)
	for name, header := range map[string]string{
		"missing":       "",
		"wrong scheme":  "Basic " + validKey,
		"no token":      "Bearer",
		"unknown key":   "Bearer mtr_BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB",
		"bare key":      validKey,
		"unknown route": "",
	} {
		t.Run(name, func(t *testing.T) {
			path := "/v1/api-keys"
			if name == "unknown route" {
				path = "/v1/nope"
			}
			rec := do(t, h, http.MethodGet, path, header, "")
			assertError(t, rec, http.StatusUnauthorized, codeUnauthenticated)
			assert.Contains(t, rec.Header().Get("WWW-Authenticate"), "Bearer")
		})
	}
}

func TestBearerSchemeIsCaseInsensitive(t *testing.T) {
	rec := do(t, newTestHandler(&fakeAuth{}, nil), http.MethodGet, "/v1/api-keys", "bearer "+validKey, "")
	assert.Equal(t, http.StatusOK, rec.Code)
}

func TestNotFoundAndMethodNotAllowedUseErrorShape(t *testing.T) {
	h := newTestHandler(&fakeAuth{}, nil)

	assertError(t, do(t, h, http.MethodGet, "/nope", "", ""), http.StatusNotFound, codeNotFound)
	assertError(t, do(t, h, http.MethodGet, "/v1/nope", "Bearer "+validKey, ""), http.StatusNotFound, codeNotFound)

	rec := do(t, h, http.MethodDelete, "/v1/api-keys", "Bearer "+validKey, "")
	assertError(t, rec, http.StatusMethodNotAllowed, codeMethodNotAllowed)
	assert.Equal(t, "GET, POST", rec.Header().Get("Allow"))

	rec = do(t, h, http.MethodPost, "/healthz", "", "")
	assertError(t, rec, http.StatusMethodNotAllowed, codeMethodNotAllowed)
}

func TestCreateKeyValidation(t *testing.T) {
	h := newTestHandler(&fakeAuth{}, nil)
	auth := "Bearer " + validKey

	for name, body := range map[string]string{
		"not json":      "{",
		"unknown field": `{"name":"x","admin":true}`,
		"two objects":   `{"name":"x"}{"name":"y"}`,
		"empty name":    `{"name":""}`,
	} {
		t.Run(name, func(t *testing.T) {
			assertError(t, do(t, h, http.MethodPost, "/v1/api-keys", auth, body), http.StatusBadRequest, codeInvalidRequest)
		})
	}

	rec := do(t, h, http.MethodPost, "/v1/api-keys", auth, `{"name":"ci"}`)
	assert.Equal(t, http.StatusCreated, rec.Code)
	assert.Contains(t, rec.Body.String(), `"key":"mtr_new"`)
}

func TestRevokeUnknownOrMalformedIDIsNotFound(t *testing.T) {
	h := newTestHandler(&fakeAuth{}, nil)
	auth := "Bearer " + validKey
	assertError(t, do(t, h, http.MethodPost, "/v1/api-keys/not-a-uuid/revoke", auth, ""), http.StatusNotFound, codeNotFound)
	assertError(t, do(t, h, http.MethodPost, "/v1/api-keys/"+uuid.NewString()+"/revoke", auth, ""), http.StatusNotFound, codeNotFound)
}

func TestInternalErrorsLeakNothing(t *testing.T) {
	h := newTestHandler(&fakeAuth{listErr: errors.New("pq: secret table detail")}, nil)
	rec := do(t, h, http.MethodGet, "/v1/api-keys", "Bearer "+validKey, "")
	assertError(t, rec, http.StatusInternalServerError, codeInternal)
	assert.NotContains(t, rec.Body.String(), "secret")
}

func TestPanicBecomes500(t *testing.T) {
	h := newTestHandler(&fakeAuth{panicList: true}, nil)
	rec := do(t, h, http.MethodGet, "/v1/api-keys", "Bearer "+validKey, "")
	assertError(t, rec, http.StatusInternalServerError, codeInternal)
}

func TestRequestID(t *testing.T) {
	h := newTestHandler(&fakeAuth{}, nil)

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/healthz", nil)
	req.Header.Set("X-Request-Id", "abc-123")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assert.Equal(t, "abc-123", rec.Header().Get("X-Request-Id"))

	req.Header.Set("X-Request-Id", "bad id with spaces")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	_, err := uuid.Parse(rec.Header().Get("X-Request-Id"))
	assert.NoError(t, err, "an unsafe client ID is replaced")
}
