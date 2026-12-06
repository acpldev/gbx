package oauthproxy

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/acpldev/gbx/internal/fsutil"
	"github.com/google/uuid"
	"github.com/klauspost/compress/zstd"
)

const (
	chatgptAuthMode              = "chatgpt_token_sharing"
	chatgptDynamicClientID       = "dynamic_agent_client"
	chatgptAgentNameHint         = "gbx"
	chatgptUserAgent             = "gbx"
	chatgptOAuthScope            = "openid profile email offline_access resource.invoke chatgpt.tokens.use.direct"
	chatgptRequiredScope         = "chatgpt.tokens.use.direct"
	chatgptOAuthCallbackPath     = "/auth/callback"
	chatgptHostIDFileName        = ".chatgpt-host-id"
	chatgptDefaultFallbackModels = "gpt-6.2-sol,gpt-6.1-sol,gpt-5.6-sol"
	chatgptZstdThresholdBytes    = 512 * 1024
	chatgptClockSkewSeconds      = int64(60)
)

var (
	chatgptOAuthIssuer       = "https://auth.openai.com"
	chatgptOAuthAuthorizeURL = "https://auth.openai.com/api/accounts/authorize"
	chatgptOAuthTokenURL     = "https://auth.openai.com/api/accounts/oauth/token"
	chatgptOAuthRevokeURL    = "https://auth.openai.com/api/accounts/oauth/revoke"
	chatgptOAuthJWKSURL      = "https://auth.openai.com/.well-known/jwks.json"
	chatgptResponsesBaseURL  = "https://api.openai.com/v1"
	chatgptOpenBrowser       = openBrowser
)

type chatgptLoginCallback struct {
	code             string
	state            string
	clientID         string
	errCode          string
	errorDescription string
}

type chatgptTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope"`
}

type chatgptVerifiedIDToken struct {
	Issuer    string
	Subject   string
	Email     string
	AccountID string
}

type chatgptReauthState struct {
	path     string
	clientID string
	subject  string
	email    string
	idToken  string
}

// loginChatGPT runs OpenAI's official open-source "Sign in with ChatGPT"
// OAuth PKCE flow (dynamic_agent_client + chatgpt.tokens.use.direct ->
// https://api.openai.com/v1) with RS256 JWKS ID-token verification.
func loginChatGPT(ctx context.Context, authDir string, opts LoginOptions) (LoginResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	hostID, err := ensureChatGPTHostID(ctx, authDir)
	if err != nil {
		return LoginResult{}, fmt.Errorf("prepare ChatGPT host identity: %w", err)
	}
	verifier, challenge, err := codexPKCE()
	if err != nil {
		return LoginResult{}, fmt.Errorf("create ChatGPT PKCE challenge: %w", err)
	}
	state, err := randomChatGPTOAuthValue(32)
	if err != nil {
		return LoginResult{}, fmt.Errorf("create ChatGPT state: %w", err)
	}
	nonce, err := randomChatGPTOAuthValue(32)
	if err != nil {
		return LoginResult{}, fmt.Errorf("create ChatGPT nonce: %w", err)
	}

	reauth := loadChatGPTReauthState(authDir, opts.ReauthCredentialFile)

	listener, err := listenChatGPTCallback(opts.CallbackPort)
	if err != nil {
		return LoginResult{}, err
	}
	resultCh := make(chan chatgptLoginCallback, 1)
	_, stopServer := serveLoopbackCallback(ctx, listener, chatgptCallbackHandler(state, resultCh))
	defer stopServer()

	// Always use 127.0.0.1 (never localhost) with the fixed /auth/callback path.
	redirectURI := "http://" + listener.Addr().String() + chatgptOAuthCallbackPath
	displayAuthURL := buildChatGPTAuthorizeURL(redirectURI, challenge, state, nonce, hostID, reauth, false)
	browserAuthURL := buildChatGPTAuthorizeURL(redirectURI, challenge, state, nonce, hostID, reauth, true)

	// Never print or log id_token_hint; displayAuthURL omits it while staying a
	// fully valid authorization URL for terminals and Web UI link extraction.
	fmt.Printf("Open %s to sign in with ChatGPT\n", displayAuthURL)
	if !opts.NoBrowser {
		_ = chatgptOpenBrowser(browserAuthURL)
	}
	fmt.Println("Waiting for ChatGPT authentication callback...")

	var result chatgptLoginCallback
	timer := time.NewTimer(5 * time.Minute)
	defer timer.Stop()
	select {
	case result = <-resultCh:
	case <-timer.C:
		return LoginResult{}, fmt.Errorf("ChatGPT authentication timed out")
	case <-ctx.Done():
		return LoginResult{}, fmt.Errorf("ChatGPT authentication: %w", ctx.Err())
	}

	if subtle.ConstantTimeCompare([]byte(result.state), []byte(state)) != 1 {
		return LoginResult{}, fmt.Errorf("ChatGPT authentication failed: state mismatch")
	}
	if result.errCode != "" {
		if strings.EqualFold(result.errCode, "access_denied") {
			return LoginResult{}, fmt.Errorf("ChatGPT sign-in was cancelled or denied; run `gbx oauth gpt` again and allow ChatGPT plan usage, or configure an API key with `gbx set`")
		}
		detail := firstNonEmptyString(result.errorDescription, result.errCode)
		return LoginResult{}, fmt.Errorf("ChatGPT authentication failed: %s", detail)
	}
	if strings.TrimSpace(result.code) == "" {
		return LoginResult{}, fmt.Errorf("ChatGPT authentication failed: missing authorization code")
	}

	issuedClientID, err := resolveChatGPTIssuedClientID(reauth.clientID, result.clientID)
	if err != nil {
		return LoginResult{}, err
	}

	client := newTimedCredentialHTTPClient(30 * time.Second)
	token, err := exchangeChatGPTCode(ctx, client, issuedClientID, result.code, redirectURI, verifier)
	if err != nil {
		return LoginResult{}, err
	}
	grantedScopes := parseScopeString(token.Scope)
	if !hasRequiredScope(grantedScopes, chatgptRequiredScope) {
		return LoginResult{}, fmt.Errorf("ChatGPT sign-in completed without ChatGPT plan usage permission (missing %s scope); run `gbx oauth gpt` again and allow ChatGPT plan usage, or configure an OpenAI API key with `gbx set`", chatgptRequiredScope)
	}
	if strings.TrimSpace(token.IDToken) == "" {
		return LoginResult{}, fmt.Errorf("ChatGPT token response missing id_token")
	}
	verified, err := verifyChatGPTIDToken(ctx, client, token.IDToken, issuedClientID, nonce, time.Now())
	if err != nil {
		return LoginResult{}, fmt.Errorf("verify ChatGPT ID token: %w", err)
	}
	if reauth.subject != "" && verified.Subject != reauth.subject {
		return LoginResult{}, fmt.Errorf("ChatGPT sign-in returned a different account than the saved connection; use a new alias for the other account or remove the existing provider first")
	}

	email := verified.Email
	if email == "" {
		email = reauth.email
	}
	now := time.Now().UTC()
	metadata := map[string]any{
		"type":              ProviderCodex,
		"auth_mode":         chatgptAuthMode,
		"issuer":            verified.Issuer,
		"subject":           verified.Subject,
		"client_id":         issuedClientID,
		"ext_agent_host_id": hostID,
		"id_token":          strings.TrimSpace(token.IDToken),
		"access_token":      strings.TrimSpace(token.AccessToken),
		"refresh_token":     strings.TrimSpace(token.RefreshToken),
		"token_type":        firstNonEmptyString(token.TokenType, "Bearer"),
		"scopes":            grantedScopes,
		"last_refresh":      now.Format(time.RFC3339),
	}
	if email != "" {
		metadata["email"] = email
	}
	if verified.AccountID != "" {
		metadata["account_id"] = verified.AccountID
	}
	if token.ExpiresIn > 0 {
		metadata["expired"] = now.Add(time.Duration(token.ExpiresIn) * time.Second).Format(time.RFC3339)
	}
	raw, err := json.MarshalIndent(metadata, "", "  ")
	if err != nil {
		return LoginResult{}, fmt.Errorf("encode ChatGPT credential: %w", err)
	}
	raw = append(raw, '\n')

	path := reauth.path
	if path == "" {
		path = filepath.Join(authDir, codexCredentialFileName(email, "", issuedClientID))
	}
	if err := writeCredentialAtomic(path, raw); err != nil {
		return LoginResult{}, err
	}
	fmt.Println("ChatGPT authentication successful")
	return LoginResult{Provider: ProviderChatGPT, Backend: ProviderCodex, Path: path}, nil
}

func listenChatGPTCallback(callbackPort int) (net.Listener, error) {
	if callbackPort > 0 {
		listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", fmt.Sprintf("%d", callbackPort)))
		if err != nil {
			return nil, fmt.Errorf("listen for ChatGPT OAuth callback on port %d: %w", callbackPort, err)
		}
		return listener, nil
	}
	listener, err := net.Listen("tcp", "127.0.0.1:1455")
	if err == nil {
		return listener, nil
	}
	// OpenAI's loopback registration allows any available 127.0.0.1 port as long
	// as the exact URI matches authorize and token exchange.
	listener, fallbackErr := net.Listen("tcp", "127.0.0.1:0")
	if fallbackErr != nil {
		return nil, fmt.Errorf("listen for ChatGPT OAuth callback: %w", err)
	}
	return listener, nil
}

func buildChatGPTAuthorizeURL(redirectURI, challenge, state, nonce, hostID string, reauth chatgptReauthState, includeIDTokenHint bool) string {
	params := url.Values{
		"ext_agent_host_id":     {hostID},
		"response_type":         {"code"},
		"redirect_uri":          {redirectURI},
		"scope":                 {chatgptOAuthScope},
		"resource":              {chatgptResponsesBaseURL},
		"state":                 {state},
		"nonce":                 {nonce},
		"code_challenge_method": {"S256"},
		"code_challenge":        {challenge},
	}
	if reauth.clientID != "" {
		params.Set("client_id", reauth.clientID)
		if reauth.email != "" {
			params.Set("login_hint", reauth.email)
		}
		if includeIDTokenHint && reauth.idToken != "" {
			params.Set("id_token_hint", reauth.idToken)
		}
	} else {
		params.Set("client_id", chatgptDynamicClientID)
		params.Set("agent_name_hint", chatgptAgentNameHint)
	}
	return chatgptOAuthAuthorizeURL + "?" + params.Encode()
}

func resolveChatGPTIssuedClientID(savedClientID, callbackClientID string) (string, error) {
	savedClientID = strings.TrimSpace(savedClientID)
	callbackClientID = strings.TrimSpace(callbackClientID)
	if savedClientID != "" {
		if callbackClientID != "" && callbackClientID != savedClientID {
			return "", fmt.Errorf("ChatGPT sign-in returned a different client ID than the saved connection; run `gbx oauth gpt` with a new alias or remove the old provider first")
		}
		return savedClientID, nil
	}
	if callbackClientID == "" || strings.EqualFold(callbackClientID, chatgptDynamicClientID) {
		return "", fmt.Errorf("ChatGPT sign-in did not return an issued client ID")
	}
	return callbackClientID, nil
}

func chatgptCallbackHandler(expectedState string, resultCh chan<- chatgptLoginCallback) http.Handler {
	var once sync.Once
	mux := http.NewServeMux()
	mux.HandleFunc(chatgptOAuthCallbackPath, func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Cache-Control", "no-store")
		writer.Header().Set("Referrer-Policy", "no-referrer")
		if request.Method != http.MethodGet {
			http.Error(writer, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		query := request.URL.Query()
		state := strings.TrimSpace(query.Get("state"))
		if subtle.ConstantTimeCompare([]byte(state), []byte(expectedState)) != 1 {
			// Unrelated or stale loopback hits must not consume or abort the
			// active browser authorization attempt.
			writeChatGPTCallbackPage(writer, false)
			return
		}
		result := chatgptLoginCallback{
			code:             strings.TrimSpace(query.Get("code")),
			state:            state,
			clientID:         strings.TrimSpace(query.Get("client_id")),
			errCode:          strings.TrimSpace(query.Get("error")),
			errorDescription: strings.TrimSpace(query.Get("error_description")),
		}
		delivered := false
		once.Do(func() {
			resultCh <- result
			delivered = true
		})
		if !delivered {
			writeChatGPTCallbackPage(writer, true)
			return
		}
		if result.errCode != "" || result.code == "" {
			writeChatGPTCallbackPage(writer, false)
			return
		}
		writeChatGPTCallbackPage(writer, true)
	})
	return mux
}

func writeChatGPTCallbackPage(writer http.ResponseWriter, success bool) {
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	status, message := "complete", "You can close this tab and return to GBX."
	if !success {
		writer.WriteHeader(http.StatusBadRequest)
		status, message = "failed", "Return to GBX for details."
	}
	title := "ChatGPT login " + status
	_, _ = fmt.Fprintf(writer,
		"<!doctype html><meta charset=\"utf-8\"><title>%s</title><h2>%s</h2><p>%s</p><script>history.replaceState(null,\"\",\"/auth/complete\");</script>",
		title, title, message)
}

func ensureChatGPTHostID(ctx context.Context, authDir string) (string, error) {
	path := filepath.Join(authDir, chatgptHostIDFileName)
	release, err := lockOAuthCredential(ctx, path)
	if err != nil {
		return "", err
	}
	defer release()
	if raw, err := os.ReadFile(path); err == nil {
		if existing := strings.TrimSpace(string(raw)); existing != "" {
			return existing, nil
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	hostID := "urn:uuid:" + uuid.NewString()
	if err := fsutil.WriteFileAtomic(path, []byte(hostID+"\n"), 0o600); err != nil {
		return "", err
	}
	return hostID, nil
}

func loadChatGPTReauthState(authDir, credentialFile string) chatgptReauthState {
	name := filepath.Base(strings.TrimSpace(credentialFile))
	if name == "" || name == "." || name == string(filepath.Separator) {
		return chatgptReauthState{}
	}
	path := filepath.Join(authDir, name)
	raw, err := os.ReadFile(path)
	if err != nil {
		return chatgptReauthState{}
	}
	var metadata map[string]any
	if json.Unmarshal(raw, &metadata) != nil {
		return chatgptReauthState{}
	}
	if !strings.EqualFold(firstMetadataString(metadata, "auth_mode"), chatgptAuthMode) {
		return chatgptReauthState{}
	}
	clientID := firstMetadataString(metadata, "client_id")
	if clientID == "" || strings.EqualFold(clientID, chatgptDynamicClientID) {
		return chatgptReauthState{}
	}
	return chatgptReauthState{
		path:     path,
		clientID: clientID,
		subject:  firstMetadataString(metadata, "subject", "sub"),
		email:    firstMetadataString(metadata, "email"),
		idToken:  firstMetadataString(metadata, "id_token"),
	}
}

func exchangeChatGPTCode(ctx context.Context, client *http.Client, clientID, code, redirectURI, verifier string) (chatgptTokenResponse, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {clientID},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {redirectURI},
		"resource":      {chatgptResponsesBaseURL},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, chatgptOAuthTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return chatgptTokenResponse{}, fmt.Errorf("exchange ChatGPT authorization code: create request: %w", err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", chatgptUserAgent)
	response, err := client.Do(request)
	if err != nil {
		return chatgptTokenResponse{}, fmt.Errorf("exchange ChatGPT authorization code: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, codexResponsesMaxErrorBytes))
	if err != nil {
		return chatgptTokenResponse{}, fmt.Errorf("exchange ChatGPT authorization code: read response: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		reqID := firstHeader(response.Header, "X-Request-Id", "Request-Id")
		reqSuffix := ""
		if reqID != "" {
			reqSuffix = fmt.Sprintf(" [request_id=%s]", reqID)
		}
		trimmed := strings.TrimSpace(string(body))
		if errCode := extractOAuthErrorCode(body); strings.EqualFold(errCode, "invalid_grant") {
			return chatgptTokenResponse{}, fmt.Errorf("exchange ChatGPT authorization code: HTTP %d%s: %s (authorization code expired/reused, or this ChatGPT account/workspace/plan is not eligible for Sign in with ChatGPT plan usage — requires an active eligible Plus/Pro plan; otherwise configure an API key with `gbx set`)", response.StatusCode, reqSuffix, trimmed)
		}
		return chatgptTokenResponse{}, fmt.Errorf("exchange ChatGPT authorization code: HTTP %d%s: %s", response.StatusCode, reqSuffix, trimmed)
	}
	var token chatgptTokenResponse
	if err := json.Unmarshal(body, &token); err != nil {
		return chatgptTokenResponse{}, fmt.Errorf("exchange ChatGPT authorization code: decode response: %w", err)
	}
	if strings.TrimSpace(token.AccessToken) == "" {
		return chatgptTokenResponse{}, fmt.Errorf("exchange ChatGPT authorization code: response missing access_token")
	}
	return token, nil
}

// RevokeCredentialFile revokes a stored ChatGPT token-sharing refresh token
// with OpenAI before local deletion. Legacy or non-ChatGPT credentials are
// ignored and return nil without making network requests.
func RevokeCredentialFile(ctx context.Context, path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var metadata map[string]any
	if json.Unmarshal(raw, &metadata) != nil {
		return nil
	}
	if !strings.EqualFold(firstMetadataString(metadata, "auth_mode"), chatgptAuthMode) {
		return nil
	}
	clientID := firstMetadataString(metadata, "client_id")
	refreshToken := firstMetadataString(metadata, "refresh_token")
	if clientID == "" || strings.EqualFold(clientID, chatgptDynamicClientID) || refreshToken == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	revokeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	form := url.Values{
		"token":           {refreshToken},
		"token_type_hint": {"refresh_token"},
		"client_id":       {clientID},
	}
	request, err := http.NewRequestWithContext(revokeCtx, http.MethodPost, chatgptOAuthRevokeURL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", chatgptUserAgent)
	client := newTimedCredentialHTTPClient(5 * time.Second)
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("revoke ChatGPT token: HTTP %d", response.StatusCode)
	}
	return nil
}

// verifyChatGPTIDToken verifies the RS256 signature of an OpenAI ID token
// against OpenAI's published JWKS and checks iss, aud, exp, nbf, nonce, and sub.
func verifyChatGPTIDToken(ctx context.Context, client *http.Client, idToken, expectedAudience, expectedNonce string, now time.Time) (chatgptVerifiedIDToken, error) {
	parts := strings.Split(strings.TrimSpace(idToken), ".")
	if len(parts) != 3 {
		return chatgptVerifiedIDToken{}, fmt.Errorf("invalid JWT format")
	}
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return chatgptVerifiedIDToken{}, fmt.Errorf("decode JWT header: %w", err)
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		return chatgptVerifiedIDToken{}, fmt.Errorf("parse JWT header: %w", err)
	}
	if header.Alg != "RS256" {
		return chatgptVerifiedIDToken{}, fmt.Errorf("unsupported ID token algorithm %q", header.Alg)
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return chatgptVerifiedIDToken{}, fmt.Errorf("decode JWT signature: %w", err)
	}

	keys, err := fetchChatGPTJWKSKeys(ctx, client, strings.TrimSpace(header.Kid))
	if err != nil {
		return chatgptVerifiedIDToken{}, err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	verifiedSig := false
	for _, pub := range keys {
		if rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sigBytes) == nil {
			verifiedSig = true
			break
		}
	}
	if !verifiedSig {
		return chatgptVerifiedIDToken{}, fmt.Errorf("ID token signature verification failed")
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return chatgptVerifiedIDToken{}, fmt.Errorf("decode JWT payload: %w", err)
	}
	var claims struct {
		Iss   string          `json:"iss"`
		Sub   string          `json:"sub"`
		Aud   json.RawMessage `json:"aud"`
		Azp   string          `json:"azp"`
		Exp   int64           `json:"exp"`
		Nbf   int64           `json:"nbf"`
		Nonce string          `json:"nonce"`
		Email string          `json:"email"`
		Auth  struct {
			AccountID string `json:"chatgpt_account_id"`
		} `json:"https://api.openai.com/auth"`
	}
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return chatgptVerifiedIDToken{}, fmt.Errorf("parse JWT claims: %w", err)
	}

	expectedIss := strings.TrimRight(strings.TrimSpace(chatgptOAuthIssuer), "/")
	actualIss := strings.TrimRight(strings.TrimSpace(claims.Iss), "/")
	if actualIss == "" || actualIss != expectedIss {
		return chatgptVerifiedIDToken{}, fmt.Errorf("unexpected ID token issuer %q", claims.Iss)
	}
	audiences, err := parseJWTAudience(claims.Aud)
	if err != nil || !slices.Contains(audiences, expectedAudience) {
		return chatgptVerifiedIDToken{}, fmt.Errorf("ID token audience does not match issued client ID")
	}
	if len(audiences) > 1 && strings.TrimSpace(claims.Azp) != "" && strings.TrimSpace(claims.Azp) != expectedAudience {
		return chatgptVerifiedIDToken{}, fmt.Errorf("ID token authorized party does not match issued client ID")
	}
	if claims.Exp <= 0 {
		return chatgptVerifiedIDToken{}, fmt.Errorf("ID token missing exp claim")
	}
	nowUnix := now.Unix()
	if nowUnix > claims.Exp+chatgptClockSkewSeconds {
		return chatgptVerifiedIDToken{}, fmt.Errorf("ID token is expired")
	}
	if claims.Nbf > 0 && nowUnix+chatgptClockSkewSeconds < claims.Nbf {
		return chatgptVerifiedIDToken{}, fmt.Errorf("ID token is not yet valid")
	}
	if subtle.ConstantTimeCompare([]byte(claims.Nonce), []byte(expectedNonce)) != 1 {
		return chatgptVerifiedIDToken{}, fmt.Errorf("ID token nonce mismatch")
	}
	sub := strings.TrimSpace(claims.Sub)
	if sub == "" {
		return chatgptVerifiedIDToken{}, fmt.Errorf("ID token missing sub claim")
	}
	return chatgptVerifiedIDToken{
		Issuer:    actualIss,
		Subject:   sub,
		Email:     strings.TrimSpace(claims.Email),
		AccountID: strings.TrimSpace(claims.Auth.AccountID),
	}, nil
}

func fetchChatGPTJWKSKeys(ctx context.Context, client *http.Client, kid string) ([]*rsa.PublicKey, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(reqCtx, http.MethodGet, chatgptOAuthJWKSURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create JWKS request: %w", err)
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", chatgptUserAgent)
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("fetch JWKS: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, codexResponsesMaxErrorBytes))
	if err != nil {
		return nil, fmt.Errorf("read JWKS response: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch JWKS: HTTP %d", response.StatusCode)
	}
	var jwks struct {
		Keys []struct {
			Kty string `json:"kty"`
			Kid string `json:"kid"`
			Use string `json:"use"`
			Alg string `json:"alg"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(body, &jwks); err != nil {
		return nil, fmt.Errorf("decode JWKS: %w", err)
	}
	keys := make([]*rsa.PublicKey, 0, len(jwks.Keys))
	for _, item := range jwks.Keys {
		if item.Kty != "RSA" {
			continue
		}
		if item.Use != "" && item.Use != "sig" {
			continue
		}
		if item.Alg != "" && item.Alg != "RS256" {
			continue
		}
		if kid != "" && item.Kid != kid {
			continue
		}
		pub, err := parseRSAPublicKeyJWK(item.N, item.E)
		if err != nil {
			continue
		}
		keys = append(keys, pub)
	}
	if len(keys) == 0 {
		if kid != "" {
			return nil, fmt.Errorf("no matching RSA signing key %q in JWKS", kid)
		}
		return nil, fmt.Errorf("no usable RSA signing keys in JWKS")
	}
	return keys, nil
}

func parseRSAPublicKeyJWK(nStr, eStr string) (*rsa.PublicKey, error) {
	nBytes, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(nStr))
	if err != nil || len(nBytes) == 0 {
		return nil, errors.New("invalid RSA modulus")
	}
	eBytes, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(eStr))
	if err != nil || len(eBytes) == 0 {
		return nil, errors.New("invalid RSA exponent")
	}
	n := new(big.Int).SetBytes(nBytes)
	eBig := new(big.Int).SetBytes(eBytes)
	if n.Sign() <= 0 || !eBig.IsInt64() {
		return nil, errors.New("invalid RSA key parameters")
	}
	e := eBig.Int64()
	if e < 3 || e > math.MaxInt {
		return nil, errors.New("invalid RSA public exponent")
	}
	return &rsa.PublicKey{N: n, E: int(e)}, nil
}

func parseJWTAudience(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 {
		return nil, errors.New("missing aud")
	}
	var single string
	if json.Unmarshal(raw, &single) == nil {
		single = strings.TrimSpace(single)
		if single == "" {
			return nil, errors.New("empty aud")
		}
		return []string{single}, nil
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(many))
	for _, entry := range many {
		if trimmed := strings.TrimSpace(entry); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("empty aud array")
	}
	return out, nil
}

func parseScopeString(raw string) []string {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return nil
	}
	out := make([]string, 0, len(fields))
	seen := make(map[string]bool, len(fields))
	for _, scope := range fields {
		if !seen[scope] {
			seen[scope] = true
			out = append(out, scope)
		}
	}
	return out
}

func parseCredentialScopes(raw any) []string {
	switch value := raw.(type) {
	case string:
		return parseScopeString(value)
	case []string:
		out := make([]string, 0, len(value))
		for _, item := range value {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(value))
		for _, item := range value {
			if s, ok := item.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		}
		return out
	default:
		return nil
	}
}

func hasRequiredScope(scopes []string, required string) bool {
	for _, scope := range scopes {
		if scope == required {
			return true
		}
	}
	return false
}

func extractOAuthErrorCode(body []byte) string {
	var parsed struct {
		Error     any    `json:"error"`
		ErrorCode string `json:"error_code"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		return ""
	}
	if s, ok := parsed.Error.(string); ok && strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s)
	}
	if m, ok := parsed.Error.(map[string]any); ok {
		if code := strings.TrimSpace(stringValue(m["code"])); code != "" {
			return code
		}
		if kind := strings.TrimSpace(stringValue(m["type"])); kind != "" {
			return kind
		}
	}
	return strings.TrimSpace(parsed.ErrorCode)
}

func isTerminalChatGPTRefreshError(code string) bool {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "invalid_grant", "invalid_refresh_token", "token_expired",
		"refresh_token_expired", "refresh_token_invalidated", "refresh_token_reused":
		return true
	default:
		return false
	}
}

func randomChatGPTOAuthValue(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func codexPKCE() (verifier, challenge string, err error) {
	// 32 random bytes -> 43 base64url chars, matching OpenAI's official
	// Sign in with ChatGPT DevKit (@siwc/local) and RFC 7636.
	random := make([]byte, 32)
	if _, err = rand.Read(random); err != nil {
		return "", "", err
	}
	verifier = base64.RawURLEncoding.EncodeToString(random)
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge, nil
}

// codexCredentialFileName derives a stable credential filename: it includes a
// short hash of the registration identity (issued client_id or legacy account
// id) to keep multiple workspaces under the same email distinct.
func codexCredentialFileName(email, planType, identityKey string) string {
	email = sanitizeCredentialIdentity(email)
	plan := strings.ToLower(strings.TrimSpace(planType))
	if identityKey != "" {
		digest := sha256.Sum256([]byte(identityKey))
		hash := hex.EncodeToString(digest[:])[:8]
		switch {
		case plan == "" && email == "":
			return fmt.Sprintf("%s-%s.json", ProviderCodex, hash)
		case plan == "":
			return fmt.Sprintf("%s-%s-%s.json", ProviderCodex, hash, email)
		case email == "":
			return fmt.Sprintf("%s-%s-%s.json", ProviderCodex, hash, plan)
		default:
			return fmt.Sprintf("%s-%s-%s-%s.json", ProviderCodex, hash, email, plan)
		}
	}
	switch {
	case plan == "" && email == "":
		return ProviderCodex + "-" + fmt.Sprintf("%d", time.Now().UnixMilli()) + ".json"
	case plan == "":
		return fmt.Sprintf("%s-%s.json", ProviderCodex, email)
	case email == "":
		return fmt.Sprintf("%s-%s.json", ProviderCodex, plan)
	default:
		return fmt.Sprintf("%s-%s-%s.json", ProviderCodex, email, plan)
	}
}

var (
	chatgptZstdEncoderOnce sync.Once
	chatgptZstdEncoder     *zstd.Encoder
	chatgptZstdEncoderErr  error
)

func compressZstd(data []byte) ([]byte, error) {
	chatgptZstdEncoderOnce.Do(func() {
		chatgptZstdEncoder, chatgptZstdEncoderErr = zstd.NewWriter(nil)
	})
	if chatgptZstdEncoderErr != nil {
		return nil, chatgptZstdEncoderErr
	}
	return chatgptZstdEncoder.EncodeAll(data, make([]byte, 0, len(data)/2)), nil
}
