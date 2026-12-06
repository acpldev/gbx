// Package oauthproxy implements gbx's local protocol and subscription
// runtimes.
//
// `gbx oauth gpt` uses OpenAI's official open-source "Sign in with ChatGPT"
// OAuth flow (dynamic_agent_client, PKCE + RS256 JWKS ID-token verification,
// chatgpt.tokens.use.direct -> https://api.openai.com/v1, with legacy Codex
// credential compatibility). Other subscription OAuth backends (grok, qoder,
// kimi, kiro, autoclaw, cursor) are experimental and non-core: they carry
// third-party account/ToS risk and may be removed in a future release. API-key
// providers and Grok Build's own login remain the primary, supported paths.
//
// Clients talk to the OpenAI Responses or Chat Completions loopback endpoints.
// GBX directly owns every data plane: Codex Responses (GPT Sign in with ChatGPT
// / legacy Codex and openai_responses API-key gateways), OpenAI Chat (manual
// API-key providers and Kimi), Grok (cli-chat-proxy Responses with Grok Build
// identity), and Cursor (Connect bidirectional agent stream). Kiro and Qoder
// run entirely on GBX-owned runtimes too. AutoClaw uses a GBX-owned OpenAI Chat
// runtime with its desktop OAuth refresh session and managed-proxy headers.
//
// Error recovery follows the data-plane owner. Every GBX-owned data plane
// first applies the shared fast-retry loop (retry.go): an upstream 429 or 5xx
// outcome is retried at most twice more after 500ms and 1s (skipping permanent
// quota/subscription-sharing usage-limit 429s). A longer Retry-After ends the
// fast loop immediately and is relayed so the client can honor the upstream
// wait without GBX sending more requests first. Per-provider recovery happens
// INSIDE one attempt: Codex Responses, Grok, and Kimi refresh once after a 401;
// Qoder uses its single bound credential and re-signs COSY per attempt. Kiro
// keeps its own longer 1/2/4s budget with per-round credential rotation
// (stacking would double the backoff).
//
// # Direct data planes
//
// Each backend's data plane is GBX-owned end-to-end. Treat these as a
// regression checklist for keeping provider traffic on the corresponding GBX
// runtime:
//
//  1. Codex Responses & Sign in with ChatGPT ownership (chatgpt_auth.go, codex_responses_*.go)
//     `gbx oauth gpt` runs OpenAI's official open-source Sign in with ChatGPT
//     PKCE flow (127.0.0.1/auth/callback, persistent ~/.gbx/auth/.chatgpt-host-id,
//     dynamic_agent_client registration, RS256 JWKS verification, resource
//     https://api.openai.com/v1, zstd compression on >=512 KiB bodies, local
//     summary compaction, and best-effort token revocation on credential removal).
//     Existing legacy Codex credentials stay compatible on the Codex backend.
//     GBX owns Responses forwarding and tool flattening, token refresh, upstream
//     errors, Responses SSE decoding, and usage.
//
//  2. Qoder direct runtime (qoder_*.go)
//     Qoder browser OAuth, refresh, COSY signing, WAF body encoding, model
//     discovery, and Responses translation all run in this process.
//     The upstream request's session_type="qodercli" is a protocol identity
//     field only; do not replace the direct runtime with a qodercli subprocess.
//
//  3. Kiro direct runtime (kiro_*.go)
//     Kiro Portal PKCE / Builder ID auth, credential refresh, model discovery,
//     Responses-to-Amazon-Q conversion, retry, and AWS EventStream decoding all
//     run in gbx. Keep Kiro's direct request path and upstream identity intact.
//
//  4. AutoClaw runtime (autoclaw_*.go)
//     `gbx oauth autoclaw` owns the Google browser callback and Aliyun human
//     verification page, then stores the returned refreshable session under
//     ~/.gbx/auth (0600). `gbx oauth autoclaw --from-desktop` remains the optional path for
//     copying AutoClaw's encrypted desktop auth.json. The loopback adapter
//     converts Responses to the managed OpenAI Chat endpoint, refreshes
//     access_token with refresh_token, sends the desktop-compatible
//     X-Authorization/X-Request-Model/X-Harness-Type headers, and never starts
//     or modifies AutoClaw at runtime.
//
//  5. Cursor direct runtime (cursor_*.go)
//     `gbx oauth cursor` runs PKCE sign-in and polls for tokens. At runtime it
//     bridges OpenAI Responses over Cursor's Connect bidirectional agent
//     stream (Run + GetUsableModels), parking the open stream across tool calls
//     so tool results resume the active turn while the client owns execution.
//
//  6. Session credentials
//     All runtimes bind 127.0.0.1 only and use a random per-session API key
//     that is never written back to ~/.gbx/config.yaml. OAuth credentials live
//     under ~/.gbx/auth and are filtered per backend so multi-login providers do
//     not share models or refresh tokens.
package oauthproxy
