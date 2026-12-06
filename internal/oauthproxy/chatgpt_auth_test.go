package oauthproxy

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

func testGenerateRS256Key(t *testing.T) (*rsa.PrivateKey, map[string]any) {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	eBytes := big.NewInt(int64(priv.PublicKey.E)).Bytes()
	jwk := map[string]any{
		"kty": "RSA",
		"kid": "test-rsa-1",
		"use": "sig",
		"alg": "RS256",
		"n":   base64.RawURLEncoding.EncodeToString(priv.PublicKey.N.Bytes()),
		"e":   base64.RawURLEncoding.EncodeToString(eBytes),
	}
	return priv, jwk
}

func testSignRS256JWT(t *testing.T, priv *rsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	header := map[string]any{"alg": "RS256", "typ": "JWT"}
	if kid != "" {
		header["kid"] = kid
	}
	hBytes, err := json.Marshal(header)
	if err != nil {
		t.Fatal(err)
	}
	pBytes, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hBytes) + "." + base64.RawURLEncoding.EncodeToString(pBytes)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatalf("sign JWT: %v", err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func overrideChatGPTEndpoints(t *testing.T, baseURL string) {
	t.Helper()
	prevIssuer := chatgptOAuthIssuer
	prevAuth := chatgptOAuthAuthorizeURL
	prevToken := chatgptOAuthTokenURL
	prevRevoke := chatgptOAuthRevokeURL
	prevJWKS := chatgptOAuthJWKSURL
	prevResp := chatgptResponsesBaseURL
	prevBrowser := chatgptOpenBrowser

	chatgptOAuthIssuer = baseURL
	chatgptOAuthAuthorizeURL = baseURL + "/api/accounts/authorize"
	chatgptOAuthTokenURL = baseURL + "/api/accounts/oauth/token"
	chatgptOAuthRevokeURL = baseURL + "/api/accounts/oauth/revoke"
	chatgptOAuthJWKSURL = baseURL + "/.well-known/jwks.json"
	chatgptResponsesBaseURL = baseURL + "/v1"

	t.Cleanup(func() {
		chatgptOAuthIssuer = prevIssuer
		chatgptOAuthAuthorizeURL = prevAuth
		chatgptOAuthTokenURL = prevToken
		chatgptOAuthRevokeURL = prevRevoke
		chatgptOAuthJWKSURL = prevJWKS
		chatgptResponsesBaseURL = prevResp
		chatgptOpenBrowser = prevBrowser
	})
}

func TestLoginChatGPTNewRegistrationAndInferenceE2E(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	priv, jwk := testGenerateRS256Key(t)

	var mu sync.Mutex
	var expectedNonce string
	var expectedRedirectURI string
	var tokenExchanges atomic.Int32
	var revokeCalls atomic.Int32
	var sawCompactUpstream atomic.Bool
	var sawZstdBody atomic.Bool
	var normalReqHeaders http.Header
	var normalReqBody map[string]any
	var modelsReqQuery string
	var modelsReqHeaders http.Header

	var serverURLStr string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/jwks.json":
			writeTestJSON(w, map[string]any{"keys": []any{jwk}})
		case "/api/accounts/oauth/token":
			tokenExchanges.Add(1)
			if err := r.ParseForm(); err != nil {
				t.Errorf("parse token form: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if r.Form.Get("grant_type") != "authorization_code" {
				t.Errorf("grant_type = %q", r.Form.Get("grant_type"))
			}
			if r.Form.Get("client_id") != "oaiapp_issued_123" {
				t.Errorf("token client_id = %q", r.Form.Get("client_id"))
			}
			if r.Form.Get("code") != "code_abc" {
				t.Errorf("token code = %q", r.Form.Get("code"))
			}
			if r.Form.Get("resource") != serverURLStr+"/v1" {
				t.Errorf("token resource = %q, want %q", r.Form.Get("resource"), serverURLStr+"/v1")
			}
			mu.Lock()
			nonce := expectedNonce
			wantRedirect := expectedRedirectURI
			mu.Unlock()
			if r.Form.Get("redirect_uri") != wantRedirect {
				t.Errorf("token redirect_uri = %q, want %q", r.Form.Get("redirect_uri"), wantRedirect)
			}
			idToken := testSignRS256JWT(t, priv, "test-rsa-1", map[string]any{
				"iss":   serverURLStr,
				"sub":   "user-sub-001",
				"aud":   "oaiapp_issued_123",
				"nonce": nonce,
				"email": "alice@example.com",
				"exp":   time.Now().Add(time.Hour).Unix(),
			})
			writeTestJSON(w, map[string]any{
				"access_token":  "at_initial",
				"refresh_token": "rt_initial",
				"id_token":      idToken,
				"token_type":    "Bearer",
				"expires_in":    3600,
				"scope":         chatgptOAuthScope,
			})
		case "/v1/models":
			mu.Lock()
			modelsReqQuery = r.URL.RawQuery
			modelsReqHeaders = r.Header.Clone()
			mu.Unlock()
			if r.Header.Get("Authorization") != "Bearer at_initial" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			writeTestJSON(w, map[string]any{
				"models": []map[string]any{
					{
						"slug":             "gpt-6.2-sol",
						"display_name":     "GPT-6.2 Sol",
						"visibility":       "list",
						"supported_in_api": true,
						"context_window":   400000,
						"input_modalities": []string{"text", "image"},
					},
					{
						"slug":             "gpt-hidden",
						"visibility":       "hide",
						"supported_in_api": true,
					},
					{
						"slug":             "gpt-web-only",
						"visibility":       "list",
						"supported_in_api": false,
					},
				},
			})
		case "/v1/responses/compact":
			sawCompactUpstream.Store(true)
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":{"code":"subscription_sharing_route_not_supported","message":"compact not supported"}}`)
		case "/v1/responses":
			if r.Header.Get("Authorization") != "Bearer at_initial" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var rawBody []byte
			var err error
			if strings.EqualFold(r.Header.Get("Content-Encoding"), "zstd") {
				sawZstdBody.Store(true)
				dec, decErr := zstd.NewReader(r.Body)
				if decErr != nil {
					t.Errorf("zstd.NewReader: %v", decErr)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				rawBody, err = io.ReadAll(dec)
				dec.Close()
			} else {
				rawBody, err = io.ReadAll(r.Body)
			}
			if err != nil {
				t.Errorf("read responses body: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var decoded map[string]any
			if err := json.Unmarshal(rawBody, &decoded); err != nil {
				t.Errorf("invalid responses JSON: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if !strings.EqualFold(r.Header.Get("Content-Encoding"), "zstd") && normalReqBody == nil {
				mu.Lock()
				normalReqHeaders = r.Header.Clone()
				normalReqBody = decoded
				mu.Unlock()
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_siwc\",\"model\":\"gpt-6.2-sol\"}}\n\n")
			_, _ = fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hello from official siwc\"}\n\n")
			_, _ = fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_siwc\",\"object\":\"response\",\"status\":\"completed\",\"output\":[{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"hello from official siwc\"}]}],\"usage\":{\"input_tokens\":5,\"output_tokens\":4}}}\n\n")
		case "/api/accounts/oauth/revoke":
			revokeCalls.Add(1)
			_ = r.ParseForm()
			if r.Form.Get("token") != "rt_initial" || r.Form.Get("token_type_hint") != "refresh_token" || r.Form.Get("client_id") != "oaiapp_issued_123" {
				t.Errorf("unexpected revoke form: %v", r.Form)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	serverURLStr = server.URL
	overrideChatGPTEndpoints(t, server.URL)

	var capturedAuthURL string
	chatgptOpenBrowser = func(target string) error {
		capturedAuthURL = target
		parsed, err := url.Parse(target)
		if err != nil {
			t.Errorf("parse auth URL: %v", err)
			return nil
		}
		q := parsed.Query()
		mu.Lock()
		expectedNonce = q.Get("nonce")
		expectedRedirectURI = q.Get("redirect_uri")
		mu.Unlock()
		go func() {
			cbURL := q.Get("redirect_uri") + "?" + url.Values{
				"code":      {"code_abc"},
				"state":     {q.Get("state")},
				"client_id": {"oaiapp_issued_123"},
			}.Encode()
			resp, err := http.Get(cbURL)
			if err == nil {
				_ = resp.Body.Close()
			}
		}()
		return nil
	}

	res, err := Login(context.Background(), ProviderChatGPT, LoginOptions{CallbackPort: 0})
	if err != nil {
		t.Fatalf("Login(gpt) error: %v", err)
	}
	if res.Provider != ProviderChatGPT || res.Backend != ProviderCodex {
		t.Fatalf("LoginResult = %+v", res)
	}
	if tokenExchanges.Load() != 1 {
		t.Fatalf("token exchanges = %d, want 1", tokenExchanges.Load())
	}

	// Verify authorize URL parameters per OpenAI spec.
	parsedAuth, err := url.Parse(capturedAuthURL)
	if err != nil {
		t.Fatalf("parse captured auth URL: %v", err)
	}
	q := parsedAuth.Query()
	if q.Get("client_id") != chatgptDynamicClientID {
		t.Fatalf("authorize client_id = %q, want %q", q.Get("client_id"), chatgptDynamicClientID)
	}
	if q.Get("agent_name_hint") != chatgptAgentNameHint {
		t.Fatalf("agent_name_hint = %q, want %q", q.Get("agent_name_hint"), chatgptAgentNameHint)
	}
	if !strings.HasPrefix(q.Get("ext_agent_host_id"), "urn:uuid:") {
		t.Fatalf("ext_agent_host_id = %q", q.Get("ext_agent_host_id"))
	}
	if !strings.HasPrefix(q.Get("redirect_uri"), "http://127.0.0.1:") || !strings.HasSuffix(q.Get("redirect_uri"), "/auth/callback") {
		t.Fatalf("redirect_uri = %q", q.Get("redirect_uri"))
	}
	if q.Get("resource") != server.URL+"/v1" || q.Get("code_challenge_method") != "S256" || q.Get("id_token_hint") != "" {
		t.Fatalf("unexpected authorize params: %v", q)
	}

	// Verify persistent host ID file exists with 0600 and is hidden from ListCredentials.
	hostIDPath := filepath.Join(home, ".gbx", "auth", chatgptHostIDFileName)
	hostInfo, err := os.Stat(hostIDPath)
	if err != nil {
		t.Fatalf("stat host ID file: %v", err)
	}
	if runtime.GOOS != "windows" && hostInfo.Mode().Perm() != 0o600 {
		t.Fatalf("host ID mode = %o, want 600", hostInfo.Mode().Perm())
	}
	creds, err := ListCredentials()
	if err != nil {
		t.Fatalf("ListCredentials: %v", err)
	}
	if len(creds) != 1 || creds[0].Backend != ProviderCodex || creds[0].FileName != filepath.Base(res.Path) {
		t.Fatalf("ListCredentials = %+v", creds)
	}

	// Verify persisted credential JSON.
	rawCred, err := os.ReadFile(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	var credMap map[string]any
	if err := json.Unmarshal(rawCred, &credMap); err != nil {
		t.Fatal(err)
	}
	if credMap["auth_mode"] != chatgptAuthMode || credMap["client_id"] != "oaiapp_issued_123" || credMap["subject"] != "user-sub-001" || credMap["email"] != "alice@example.com" {
		t.Fatalf("unexpected saved credential: %+v", credMap)
	}
	safe := safeAuthMetadata(credMap)
	for _, secret := range []string{"access_token", "refresh_token", "id_token", "ext_agent_host_id"} {
		if _, leaked := safe[secret]; leaked {
			t.Fatalf("safeAuthMetadata leaked %q", secret)
		}
	}

	// Start runtime and verify /v1/models discovery, /v1/responses headers, zstd, and local compaction.
	rt, err := StartOAuth(context.Background(), ProviderCodex, "", filepath.Base(res.Path))
	if err != nil {
		t.Fatalf("StartOAuth error: %v", err)
	}
	defer rt.Stop()
	if len(rt.Models()) != 1 || rt.Models()[0] != "gpt-6.2-sol" {
		t.Fatalf("discovered models = %v, want [gpt-6.2-sol]", rt.Models())
	}
	if modelsReqQuery != "" {
		t.Fatalf("/v1/models should not send query params, got %q", modelsReqQuery)
	}
	if modelsReqHeaders.Get("User-Agent") != chatgptUserAgent || modelsReqHeaders.Get("Chatgpt-Account-Id") != "" || modelsReqHeaders.Get("Originator") != "" {
		t.Fatalf("unexpected /v1/models headers: %v", modelsReqHeaders)
	}

	// Normal inference call: verify SIWC preview-limitations normalization
	// (system hoisted to instructions/developer, unsupported fields &
	// prompt_cache_breakpoint stripped, clean headers, no client_metadata).
	reqBody := `{
		"model":"gpt-6.2-sol",
		"max_output_tokens":128,
		"temperature":0.2,
		"top_p":0.9,
		"metadata":{"k":"v"},
		"prompt_cache_retention":"24h",
		"safety_identifier":"safe-1",
		"truncation":"auto",
		"user":"u1",
		"stream":true,
		"input":[
			{"role":"system","content":"be brief"},
			{"role":"user","content":[{"type":"input_text","text":"ping","prompt_cache_breakpoint":{"mode":"explicit"}}]},
			{"role":"system","content":"mid reminder"}
		]
	}`
	req, _ := http.NewRequest(http.MethodPost, rt.Endpoint()+"/responses", strings.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer "+rt.APIKey())
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	respBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(respBytes), "hello from official siwc") {
		t.Fatalf("responses status=%d body=%s", resp.StatusCode, respBytes)
	}
	if normalReqHeaders.Get("User-Agent") != chatgptUserAgent || normalReqHeaders.Get("Originator") != "" || normalReqHeaders.Get("Chatgpt-Account-Id") != "" {
		t.Fatalf("unexpected responses headers: %v", normalReqHeaders)
	}
	if normalReqHeaders.Get("session-id") == "" || normalReqHeaders.Get("thread-id") == "" {
		t.Fatalf("missing session affinity headers: %v", normalReqHeaders)
	}
	for _, forbidden := range []string{"max_output_tokens", "temperature", "top_p", "metadata", "prompt_cache_retention", "safety_identifier", "truncation", "user", "client_metadata"} {
		if _, present := normalReqBody[forbidden]; present {
			t.Fatalf("SIWC unsupported field %q should be stripped: %+v", forbidden, normalReqBody)
		}
	}
	if normalReqBody["instructions"] != "be brief" {
		t.Fatalf("leading system message should be hoisted to instructions, got %v", normalReqBody["instructions"])
	}
	encodedNormal, _ := json.Marshal(normalReqBody)
	if strings.Contains(string(encodedNormal), "prompt_cache_breakpoint") {
		t.Fatalf("prompt_cache_breakpoint should be stripped: %s", encodedNormal)
	}
	if strings.Contains(string(encodedNormal), `"role":"system"`) {
		t.Fatalf("role:system should not appear in SIWC input: %s", encodedNormal)
	}
	if !strings.Contains(string(encodedNormal), `"role":"developer"`) {
		t.Fatalf("mid-conversation system should be rewritten to developer: %s", encodedNormal)
	}
	if normalReqBody["store"] != false || normalReqBody["stream"] != true {
		t.Fatalf("store/stream flags = %v / %v", normalReqBody["store"], normalReqBody["stream"])
	}

	// Large request (>512 KiB) must be zstd-compressed.
	largeText := strings.Repeat("abcdefghij", 60*1024)
	largePayload, _ := json.Marshal(map[string]any{
		"model":  "gpt-6.2-sol",
		"stream": true,
		"input":  []map[string]any{{"role": "user", "content": largeText}},
	})
	largeReq, _ := http.NewRequest(http.MethodPost, rt.Endpoint()+"/responses", bytes.NewReader(largePayload))
	largeReq.Header.Set("Authorization", "Bearer "+rt.APIKey())
	largeReq.Header.Set("Content-Type", "application/json")
	largeResp, err := http.DefaultClient.Do(largeReq)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, largeResp.Body)
	_ = largeResp.Body.Close()
	if largeResp.StatusCode != http.StatusOK || !sawZstdBody.Load() {
		t.Fatalf("large request status=%d sawZstd=%t", largeResp.StatusCode, sawZstdBody.Load())
	}

	// Compaction must stay local (never hit upstream /v1/responses/compact).
	compactReq, _ := http.NewRequest(http.MethodPost, rt.Endpoint()+"/responses/compact",
		strings.NewReader(`{"model":"gpt-6.2-sol","input":[{"type":"message","role":"user","content":"remember secret alpha"}]}`))
	compactReq.Header.Set("Authorization", "Bearer "+rt.APIKey())
	compactReq.Header.Set("Content-Type", "application/json")
	compactResp, err := http.DefaultClient.Do(compactReq)
	if err != nil {
		t.Fatal(err)
	}
	compactBytes, _ := io.ReadAll(compactResp.Body)
	_ = compactResp.Body.Close()
	if compactResp.StatusCode != http.StatusOK || sawCompactUpstream.Load() || !strings.Contains(string(compactBytes), `"response.compaction"`) {
		t.Fatalf("compact status=%d sawUpstream=%t body=%s", compactResp.StatusCode, sawCompactUpstream.Load(), compactBytes)
	}

	// Best-effort token revocation on logout/delete.
	if err := RevokeCredentialFile(context.Background(), res.Path); err != nil {
		t.Fatalf("RevokeCredentialFile: %v", err)
	}
	if revokeCalls.Load() != 1 {
		t.Fatalf("revoke calls = %d, want 1", revokeCalls.Load())
	}
}

func TestLoginChatGPTReauthorizationReusesClientIDAndVerifiesSubject(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	authDir := filepath.Join(home, ".gbx", "auth")
	if err := os.MkdirAll(authDir, 0o700); err != nil {
		t.Fatal(err)
	}
	existingFile := "codex-existing-alice.json"
	existingPath := filepath.Join(authDir, existingFile)
	existingCred := map[string]any{
		"type":              ProviderCodex,
		"auth_mode":         chatgptAuthMode,
		"client_id":         "oaiapp_existing_99",
		"subject":           "sub-alice",
		"email":             "alice@example.com",
		"id_token":          "old.id.token",
		"access_token":      "old-access",
		"refresh_token":     "old-refresh",
		"ext_agent_host_id": "urn:uuid:11111111-1111-1111-1111-111111111111",
		"scopes":            []string{chatgptRequiredScope},
	}
	rawExisting, _ := json.Marshal(existingCred)
	if err := os.WriteFile(existingPath, rawExisting, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(authDir, chatgptHostIDFileName), []byte("urn:uuid:11111111-1111-1111-1111-111111111111\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	priv, jwk := testGenerateRS256Key(t)
	var mu sync.Mutex
	var lastNonce string
	var returnSub = "sub-alice"

	var serverURLStr string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/jwks.json":
			writeTestJSON(w, map[string]any{"keys": []any{jwk}})
		case "/api/accounts/oauth/token":
			_ = r.ParseForm()
			if r.Form.Get("client_id") != "oaiapp_existing_99" {
				t.Errorf("reauth exchange client_id = %q", r.Form.Get("client_id"))
			}
			mu.Lock()
			nonce := lastNonce
			sub := returnSub
			mu.Unlock()
			idToken := testSignRS256JWT(t, priv, "test-rsa-1", map[string]any{
				"iss":   serverURLStr,
				"sub":   sub,
				"aud":   "oaiapp_existing_99",
				"nonce": nonce,
				"email": "alice@example.com",
				"exp":   time.Now().Add(time.Hour).Unix(),
			})
			writeTestJSON(w, map[string]any{
				"access_token":  "at_reauth",
				"refresh_token": "rt_reauth",
				"id_token":      idToken,
				"expires_in":    3600,
				"scope":         chatgptOAuthScope,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	serverURLStr = server.URL
	overrideChatGPTEndpoints(t, server.URL)

	// Confirm display URL never includes id_token_hint even when reauthorizing.
	reauthState := loadChatGPTReauthState(authDir, existingFile)
	displayURL := buildChatGPTAuthorizeURL("http://127.0.0.1:1455/auth/callback", "chal", "st", "nc", "urn:uuid:1", reauthState, false)
	if strings.Contains(displayURL, "id_token_hint") || strings.Contains(displayURL, "old.id.token") {
		t.Fatalf("display URL leaked id_token_hint: %s", displayURL)
	}
	if strings.Contains(displayURL, "agent_name_hint") {
		t.Fatalf("reauth URL should omit agent_name_hint: %s", displayURL)
	}

	// 1. Successful reauth when callback omits client_id.
	var browserURL string
	chatgptOpenBrowser = func(target string) error {
		browserURL = target
		parsed, _ := url.Parse(target)
		q := parsed.Query()
		mu.Lock()
		lastNonce = q.Get("nonce")
		mu.Unlock()
		go func() {
			cbURL := q.Get("redirect_uri") + "?" + url.Values{
				"code":  {"code_reauth"},
				"state": {q.Get("state")},
			}.Encode()
			resp, err := http.Get(cbURL)
			if err == nil {
				_ = resp.Body.Close()
			}
		}()
		return nil
	}

	res, err := Login(context.Background(), ProviderChatGPT, LoginOptions{ReauthCredentialFile: existingFile})
	if err != nil {
		t.Fatalf("reauth Login failed: %v", err)
	}
	if res.Path != existingPath {
		t.Fatalf("reauth path = %q, want %q", res.Path, existingPath)
	}
	parsedBrowser, _ := url.Parse(browserURL)
	bq := parsedBrowser.Query()
	if bq.Get("client_id") != "oaiapp_existing_99" || bq.Get("agent_name_hint") != "" ||
		bq.Get("login_hint") != "alice@example.com" || bq.Get("id_token_hint") != "old.id.token" ||
		bq.Get("ext_agent_host_id") != "urn:uuid:11111111-1111-1111-1111-111111111111" {
		t.Fatalf("unexpected reauth browser URL params: %v", bq)
	}

	// 2. Reject callback returning a different client_id on reauth.
	chatgptOpenBrowser = func(target string) error {
		parsed, _ := url.Parse(target)
		q := parsed.Query()
		go func() {
			cbURL := q.Get("redirect_uri") + "?" + url.Values{
				"code":      {"code_other_client"},
				"state":     {q.Get("state")},
				"client_id": {"oaiapp_different"},
			}.Encode()
			resp, err := http.Get(cbURL)
			if err == nil {
				_ = resp.Body.Close()
			}
		}()
		return nil
	}
	if _, err := Login(context.Background(), ProviderChatGPT, LoginOptions{ReauthCredentialFile: existingFile}); err == nil || !strings.Contains(err.Error(), "different client ID") {
		t.Fatalf("expected different client ID error, got: %v", err)
	}

	// 3. Reject ID token returning a different subject on reauth.
	mu.Lock()
	returnSub = "sub-bob-other"
	mu.Unlock()
	chatgptOpenBrowser = func(target string) error {
		parsed, _ := url.Parse(target)
		q := parsed.Query()
		mu.Lock()
		lastNonce = q.Get("nonce")
		mu.Unlock()
		go func() {
			cbURL := q.Get("redirect_uri") + "?" + url.Values{
				"code":  {"code_other_sub"},
				"state": {q.Get("state")},
			}.Encode()
			resp, err := http.Get(cbURL)
			if err == nil {
				_ = resp.Body.Close()
			}
		}()
		return nil
	}
	if _, err := Login(context.Background(), ProviderChatGPT, LoginOptions{ReauthCredentialFile: existingFile}); err == nil || !strings.Contains(err.Error(), "different account") {
		t.Fatalf("expected different account error, got: %v", err)
	}
}

func TestLoginChatGPTValidationErrors(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	priv, jwk := testGenerateRS256Key(t)
	otherPriv, _ := testGenerateRS256Key(t)

	var tokenCalls atomic.Int32
	var tokenScope = "openid profile email"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/jwks.json":
			writeTestJSON(w, map[string]any{"keys": []any{jwk}})
		case "/api/accounts/oauth/token":
			tokenCalls.Add(1)
			writeTestJSON(w, map[string]any{
				"access_token":  "at_noscope",
				"refresh_token": "rt_noscope",
				"id_token":      "unused",
				"expires_in":    3600,
				"scope":         tokenScope,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	overrideChatGPTEndpoints(t, server.URL)

	// 1. access_denied stops cleanly without exchanging code.
	chatgptOpenBrowser = func(target string) error {
		parsed, _ := url.Parse(target)
		q := parsed.Query()
		go func() {
			cbURL := q.Get("redirect_uri") + "?" + url.Values{
				"error": {"access_denied"},
				"state": {q.Get("state")},
			}.Encode()
			resp, err := http.Get(cbURL)
			if err == nil {
				_ = resp.Body.Close()
			}
		}()
		return nil
	}
	if _, err := Login(context.Background(), ProviderChatGPT, LoginOptions{}); err == nil || !strings.Contains(err.Error(), "cancelled or denied") {
		t.Fatalf("expected access_denied error, got: %v", err)
	}
	if tokenCalls.Load() != 0 {
		t.Fatalf("access_denied should not call token endpoint, got %d calls", tokenCalls.Load())
	}

	// 2. Callback returning dynamic_agent_client must be rejected without exchanging.
	chatgptOpenBrowser = func(target string) error {
		parsed, _ := url.Parse(target)
		q := parsed.Query()
		go func() {
			cbURL := q.Get("redirect_uri") + "?" + url.Values{
				"code":      {"c1"},
				"state":     {q.Get("state")},
				"client_id": {chatgptDynamicClientID},
			}.Encode()
			resp, err := http.Get(cbURL)
			if err == nil {
				_ = resp.Body.Close()
			}
		}()
		return nil
	}
	if _, err := Login(context.Background(), ProviderChatGPT, LoginOptions{}); err == nil || !strings.Contains(err.Error(), "issued client ID") {
		t.Fatalf("expected missing issued client ID error, got: %v", err)
	}
	if tokenCalls.Load() != 0 {
		t.Fatalf("missing client_id should not call token endpoint")
	}

	// 3. Missing chatgpt.tokens.use.direct scope must fail with guidance.
	chatgptOpenBrowser = func(target string) error {
		parsed, _ := url.Parse(target)
		q := parsed.Query()
		go func() {
			cbURL := q.Get("redirect_uri") + "?" + url.Values{
				"code":      {"c2"},
				"state":     {q.Get("state")},
				"client_id": {"oaiapp_valid"},
			}.Encode()
			resp, err := http.Get(cbURL)
			if err == nil {
				_ = resp.Body.Close()
			}
		}()
		return nil
	}
	if _, err := Login(context.Background(), ProviderChatGPT, LoginOptions{}); err == nil || !strings.Contains(err.Error(), chatgptRequiredScope) {
		t.Fatalf("expected missing scope error, got: %v", err)
	}

	// 4. RS256 ID token claim & signature checks.
	now := time.Now()
	client := server.Client()
	baseClaims := func() map[string]any {
		return map[string]any{
			"iss":   server.URL,
			"sub":   "sub-1",
			"aud":   []string{"oaiapp_valid"},
			"nonce": "nonce-ok",
			"exp":   now.Add(time.Hour).Unix(),
		}
	}
	validJWT := testSignRS256JWT(t, priv, "test-rsa-1", baseClaims())
	if got, err := verifyChatGPTIDToken(context.Background(), client, validJWT, "oaiapp_valid", "nonce-ok", now); err != nil || got.Subject != "sub-1" {
		t.Fatalf("valid array-aud ID token failed: %+v, %v", got, err)
	}

	badSigJWT := testSignRS256JWT(t, otherPriv, "test-rsa-1", baseClaims())
	if _, err := verifyChatGPTIDToken(context.Background(), client, badSigJWT, "oaiapp_valid", "nonce-ok", now); err == nil {
		t.Fatal("expected invalid signature rejection")
	}

	wrongNonce := baseClaims()
	wrongNonce["nonce"] = "nonce-wrong"
	if _, err := verifyChatGPTIDToken(context.Background(), client, testSignRS256JWT(t, priv, "test-rsa-1", wrongNonce), "oaiapp_valid", "nonce-ok", now); err == nil {
		t.Fatal("expected nonce mismatch rejection")
	}

	wrongAud := baseClaims()
	wrongAud["aud"] = "oaiapp_other"
	if _, err := verifyChatGPTIDToken(context.Background(), client, testSignRS256JWT(t, priv, "test-rsa-1", wrongAud), "oaiapp_valid", "nonce-ok", now); err == nil {
		t.Fatal("expected aud mismatch rejection")
	}

	expired := baseClaims()
	expired["exp"] = now.Add(-5 * time.Minute).Unix()
	if _, err := verifyChatGPTIDToken(context.Background(), client, testSignRS256JWT(t, priv, "test-rsa-1", expired), "oaiapp_valid", "nonce-ok", now); err == nil {
		t.Fatal("expected expired token rejection")
	}

	wrongIss := baseClaims()
	wrongIss["iss"] = "https://evil.example"
	if _, err := verifyChatGPTIDToken(context.Background(), client, testSignRS256JWT(t, priv, "test-rsa-1", wrongIss), "oaiapp_valid", "nonce-ok", now); err == nil {
		t.Fatal("expected wrong issuer rejection")
	}
}

func TestChatGPTTokenSharingRefreshAndNonRetryableErrors(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	authDir := filepath.Join(home, ".gbx", "auth")
	if err := os.MkdirAll(authDir, 0o700); err != nil {
		t.Fatal(err)
	}

	prevBackoff := upstreamFastRetryBackoff
	upstreamFastRetryBackoff = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() { upstreamFastRetryBackoff = prevBackoff })

	var refreshCalls atomic.Int32
	var responsesCalls atomic.Int32
	var refreshMode atomic.Int32  // 0=ok, 1=invalid_grant
	var responseMode atomic.Int32 // 0=401-then-200, 1=429-usage-limit, 2=503-then-200

	var serverURLStr string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/accounts/oauth/token":
			refreshCalls.Add(1)
			_ = r.ParseForm()
			if r.Form.Get("grant_type") != "refresh_token" ||
				r.Form.Get("client_id") != "oaiapp_ref_1" ||
				r.Form.Get("resource") != serverURLStr+"/v1" ||
				r.Form.Get("scope") != "" {
				t.Errorf("unexpected ChatGPT refresh form: %v", r.Form)
			}
			if refreshMode.Load() == 1 {
				w.WriteHeader(http.StatusBadRequest)
				writeTestJSON(w, map[string]any{"error": "invalid_grant"})
				return
			}
			writeTestJSON(w, map[string]any{
				"access_token":  "at_refreshed",
				"refresh_token": "rt_rotated",
				"expires_in":    3600,
				"scope":         chatgptOAuthScope,
			})
		case "/v1/models":
			writeTestJSON(w, map[string]any{
				"models": []map[string]any{{"slug": "gpt-6.2-sol", "visibility": "list", "supported_in_api": true}},
			})
		case "/v1/responses":
			call := responsesCalls.Add(1)
			switch responseMode.Load() {
			case 0:
				if r.Header.Get("Authorization") == "Bearer at_stale" {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = io.WriteString(w, `{"detail":"token expired"}`)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_ok\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"refreshed-ok\"}]}],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n")
			case 1:
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, `{"error":{"code":"subscription_sharing_usage_limit_exceeded","message":"Usage limit exceeded"}}`)
			case 2:
				if call == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = io.WriteString(w, `{"error":{"code":"subscription_sharing_usage_unavailable","message":"Temporary outage"}}`)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_503_ok\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"recovered\"}]}],\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n")
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	serverURLStr = server.URL
	overrideChatGPTEndpoints(t, server.URL)

	credPath := filepath.Join(authDir, "codex-siwc-refresh.json")
	credJSON := `{"type":"codex","auth_mode":"chatgpt_token_sharing","client_id":"oaiapp_ref_1","subject":"sub-1","email":"alice@example.com","access_token":"at_stale","refresh_token":"rt_old","scopes":["chatgpt.tokens.use.direct"]}`
	if err := os.WriteFile(credPath, []byte(credJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	rt, err := StartOAuth(context.Background(), ProviderCodex, "", filepath.Base(credPath))
	if err != nil {
		t.Fatalf("StartOAuth: %v", err)
	}
	defer rt.Stop()

	// 1. 401 refreshes with issued client_id + resource and rotates refresh_token on disk.
	req, _ := http.NewRequest(http.MethodPost, rt.Endpoint()+"/responses", strings.NewReader(`{"model":"gpt-6.2-sol","stream":true,"input":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer "+rt.APIKey())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "refreshed-ok") {
		t.Fatalf("refresh status=%d body=%s", resp.StatusCode, body)
	}
	if refreshCalls.Load() != 1 {
		t.Fatalf("refresh calls = %d, want 1", refreshCalls.Load())
	}
	stored, _ := os.ReadFile(credPath)
	if !bytes.Contains(stored, []byte(`"refresh_token": "rt_rotated"`)) || !bytes.Contains(stored, []byte(`"client_id": "oaiapp_ref_1"`)) {
		t.Fatalf("rotated credential missing expected fields: %s", stored)
	}

	// 2. 429 subscription_sharing_usage_limit_exceeded must NOT fast-retry.
	responsesCalls.Store(0)
	responseMode.Store(1)
	req2, _ := http.NewRequest(http.MethodPost, rt.Endpoint()+"/responses", strings.NewReader(`{"model":"gpt-6.2-sol","stream":true,"input":[{"role":"user","content":"hi"}]}`))
	req2.Header.Set("Authorization", "Bearer "+rt.APIKey())
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusTooManyRequests || responsesCalls.Load() != 1 {
		t.Fatalf("429 usage limit status=%d calls=%d, want 429 with 1 call (no fast retry)", resp2.StatusCode, responsesCalls.Load())
	}

	// 3. 503 subscription_sharing_usage_unavailable SHOULD fast-retry and succeed.
	responsesCalls.Store(0)
	responseMode.Store(2)
	req3, _ := http.NewRequest(http.MethodPost, rt.Endpoint()+"/responses", strings.NewReader(`{"model":"gpt-6.2-sol","stream":true,"input":[{"role":"user","content":"hi"}]}`))
	req3.Header.Set("Authorization", "Bearer "+rt.APIKey())
	resp3, err := http.DefaultClient.Do(req3)
	if err != nil {
		t.Fatal(err)
	}
	body3, _ := io.ReadAll(resp3.Body)
	_ = resp3.Body.Close()
	if resp3.StatusCode != http.StatusOK || responsesCalls.Load() != 2 || !strings.Contains(string(body3), "recovered") {
		t.Fatalf("503 retry status=%d calls=%d body=%s", resp3.StatusCode, responsesCalls.Load(), body3)
	}

	// 4. Terminal invalid_grant on refresh surfaces 401 and preserves client_id on disk.
	refreshMode.Store(1)
	authorizer := &codexOAuthAuthorizer{path: credPath, client: server.Client()}
	if _, err := authorizer.authorize(context.Background(), true); err == nil || !strings.Contains(err.Error(), "invalid_grant") {
		t.Fatalf("expected invalid_grant error, got: %v", err)
	}
	stillStored, _ := os.ReadFile(credPath)
	if !bytes.Contains(stillStored, []byte(`"client_id": "oaiapp_ref_1"`)) {
		t.Fatalf("terminal refresh failure must preserve client_id for reauth: %s", stillStored)
	}
}

func TestChatGPTPKCECallbackHardeningAndExchangeDiagnostics(t *testing.T) {
	// 1. PKCE verifier is 43 base64url chars (32 random bytes), matching OpenAI DevKit.
	verifier, challenge, err := codexPKCE()
	if err != nil {
		t.Fatal(err)
	}
	if len(verifier) != 43 || len(challenge) != 43 {
		t.Fatalf("PKCE lengths verifier=%d challenge=%d, want 43/43", len(verifier), len(challenge))
	}
	sum := sha256.Sum256([]byte(verifier))
	if want := base64.RawURLEncoding.EncodeToString(sum[:]); challenge != want {
		t.Fatalf("challenge = %q, want %q", challenge, want)
	}

	// 2. Callback handler ignores HEAD and wrong-state requests without consuming resultCh.
	resultCh := make(chan chatgptLoginCallback, 1)
	handler := chatgptCallbackHandler("good-state", resultCh)

	headRec := httptest.NewRecorder()
	handler.ServeHTTP(headRec, httptest.NewRequest(http.MethodHead, "/auth/callback?code=c0&state=good-state", nil))
	if headRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("HEAD status = %d, want 405", headRec.Code)
	}

	wrongRec := httptest.NewRecorder()
	handler.ServeHTTP(wrongRec, httptest.NewRequest(http.MethodGet, "/auth/callback?code=c0&state=stale-state", nil))
	if wrongRec.Code != http.StatusBadRequest {
		t.Fatalf("wrong-state status = %d, want 400", wrongRec.Code)
	}
	select {
	case unexpected := <-resultCh:
		t.Fatalf("unrelated request consumed resultCh: %+v", unexpected)
	default:
	}

	okRec := httptest.NewRecorder()
	handler.ServeHTTP(okRec, httptest.NewRequest(http.MethodGet, "/auth/callback?code=c1&state=good-state&client_id=oaiapp_1", nil))
	if okRec.Code != http.StatusOK {
		t.Fatalf("valid callback status = %d, want 200", okRec.Code)
	}
	if okRec.Header().Get("Cache-Control") != "no-store" || okRec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("missing privacy/cache headers: %v", okRec.Header())
	}
	if !strings.Contains(okRec.Body.String(), "history.replaceState") {
		t.Fatalf("callback page missing history.replaceState: %s", okRec.Body.String())
	}
	got := <-resultCh
	if got.code != "c1" || got.clientID != "oaiapp_1" {
		t.Fatalf("callback result = %+v", got)
	}

	// 3. exchangeChatGPTCode preserves HTTP status, x-request-id, and raw body on invalid_grant.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Request-Id", "req-debug-42")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
	}))
	defer srv.Close()
	overrideChatGPTEndpoints(t, srv.URL)
	_, err = exchangeChatGPTCode(context.Background(), srv.Client(), "oaiapp_1", "code_1", "http://127.0.0.1:1455/auth/callback", verifier)
	if err == nil || !strings.Contains(err.Error(), "req-debug-42") || !strings.Contains(err.Error(), `{"error":"invalid_grant"}`) {
		t.Fatalf("expected raw body and request_id in error, got: %v", err)
	}

	// 4. normalizeChatGPTTokenSharingPayload converts string input into an array.
	payload := map[string]any{"input": "hello", "max_output_tokens": 64}
	normalizeChatGPTTokenSharingPayload(payload)
	items, ok := payload["input"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("string input not wrapped as array: %#v", payload["input"])
	}
	if _, exists := payload["max_output_tokens"]; exists {
		t.Fatalf("max_output_tokens not stripped: %#v", payload)
	}
}
