package oauthproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	qoderMaxQuotaBytes       = int64(512 << 10)
	qoderQuotaDefaultTimeout = 10 * time.Second
)

type qoderQuotaHTTPError struct {
	status int
}

func (e *qoderQuotaHTTPError) Error() string {
	return fmt.Sprintf("Qoder quota HTTP %d", e.status)
}

func qoderQuotaBaseCandidates() []string {
	primary := strings.TrimRight(strings.TrimSpace(qoderOpenAPIBaseURL), "/")
	fallback := strings.TrimRight(strings.TrimSpace(qoderOpenAPIFallbackBaseURL), "/")
	bases := make([]string, 0, 2)
	if primary != "" {
		bases = append(bases, primary)
	}
	if fallback != "" && !strings.EqualFold(fallback, primary) {
		bases = append(bases, fallback)
	}
	return bases
}

// fetchQuotaSnapshot performs a safe, read-only query of Qoder's quota API
// using the runtime's bound credential pool. Raw OAuth tokens never leave
// oauthproxy or appear in returned errors.
func (service *qoderService) fetchQuotaSnapshot(ctx context.Context) (*RuntimeQuotaSnapshot, error) {
	if service == nil || service.pool == nil {
		return nil, fmt.Errorf("Qoder runtime has no credential pool")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, qoderQuotaDefaultTimeout)
		defer cancel()
	}
	credentials, err := service.pool.ordered()
	if err != nil {
		return nil, fmt.Errorf("load Qoder credential: %w", err)
	}
	if len(credentials) == 0 {
		return nil, fmt.Errorf("no active Qoder credentials")
	}

	var lastErr error
	for _, candidate := range credentials {
		cred, usableErr := service.pool.usable(ctx, candidate, false)
		if usableErr != nil {
			lastErr = fmt.Errorf("Qoder credential unavailable")
			continue
		}
		snapshot, fetchErr := service.fetchQuotaWithCredential(ctx, cred)
		if fetchErr == nil && snapshot != nil {
			return snapshot, nil
		}
		lastErr = fetchErr
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("Qoder quota unavailable")
	}
	return nil, lastErr
}

func (service *qoderService) fetchQuotaWithCredential(ctx context.Context, cred *qoderCredential) (*RuntimeQuotaSnapshot, error) {
	bases := qoderQuotaBaseCandidates()
	if len(bases) == 0 {
		return nil, fmt.Errorf("Qoder quota endpoint is not configured")
	}
	refreshed := false
	var lastErr error
	for _, base := range bases {
		endpoint := base + "/api/v2/quota/usage"
		body, status, err := service.doQoderQuotaGET(ctx, endpoint, cred.accessToken)
		if status == http.StatusUnauthorized && !refreshed {
			refreshed = true
			if nextCred, refreshErr := service.pool.usable(ctx, cred, true); refreshErr == nil && nextCred != nil {
				cred = nextCred
				body, status, err = service.doQoderQuotaGET(ctx, endpoint, cred.accessToken)
			}
		}
		if err != nil {
			lastErr = err
			continue
		}
		if status < 200 || status >= 300 {
			lastErr = &qoderQuotaHTTPError{status: status}
			continue
		}
		snapshot, parseErr := parseQoderQuotaPayload(body)
		if parseErr != nil {
			lastErr = parseErr
			continue
		}
		if strings.TrimSpace(snapshot.Plan) == "" {
			if plan := service.fetchQoderPlanFromUserInfo(ctx, base, cred.accessToken); plan != "" {
				snapshot.Plan = plan
				if len(snapshot.Quotas) > 0 && snapshot.Quotas[0].Label == "Plan Credits" {
					snapshot.Quotas[0].Label = plan
				}
			}
		}
		return snapshot, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("Qoder quota unavailable")
	}
	return nil, lastErr
}

func (service *qoderService) doQoderQuotaGET(ctx context.Context, endpoint, accessToken string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("build Qoder quota request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(accessToken))
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "gbx")

	resp, err := doCredentialRequest(service.client, req)
	if err != nil {
		return nil, 0, fmt.Errorf("Qoder quota request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, qoderMaxQuotaBytes))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("read Qoder quota response: %w", err)
	}
	return body, resp.StatusCode, nil
}

func (service *qoderService) fetchQoderPlanFromUserInfo(ctx context.Context, base, accessToken string) string {
	endpoint := strings.TrimRight(base, "/") + "/api/v1/userinfo"
	body, status, err := service.doQoderQuotaGET(ctx, endpoint, accessToken)
	if err != nil || status < 200 || status >= 300 {
		return ""
	}
	return parseQoderUserInfoPlan(body)
}

func parseQoderUserInfoPlan(body []byte) string {
	payload, err := decodeQoderJSONObject(body)
	if err != nil || len(payload) == 0 {
		return ""
	}
	root := payload
	if data, ok := payload["data"].(map[string]any); ok && len(data) > 0 {
		root = data
	}
	if plan := extractQoderPlanName(root); plan != "" {
		return plan
	}
	if root != nil && payload != nil {
		return extractQoderPlanName(payload)
	}
	return ""
}

func parseQoderQuotaPayload(body []byte) (*RuntimeQuotaSnapshot, error) {
	payload, err := decodeQoderJSONObject(body)
	if err != nil {
		return nil, fmt.Errorf("decode Qoder quota: %w", err)
	}
	if len(payload) == 0 {
		return nil, errors.New("Qoder quota response is empty")
	}

	root := payload
	if data, ok := payload["data"].(map[string]any); ok && len(data) > 0 {
		root = data
	} else if success, hasSuccess := payload["success"].(bool); hasSuccess && !success {
		return nil, errors.New("Qoder quota request rejected")
	}

	plan := extractQoderPlanName(root)
	if plan == "" {
		plan = extractQoderPlanName(payload)
	}

	userQuotaRaw := qoderLookupMap(root, "userQuota", "user_quota")
	if plan == "" && userQuotaRaw != nil {
		plan = extractQoderPlanName(userQuotaRaw)
	}
	orgRaw := qoderLookupAny(root, "orgResourcePackage", "org_resource_package", "orgResourcePackages", "org_resource_packages", "orgQuota", "org_quota")
	if plan == "" {
		if orgMap, ok := orgRaw.(map[string]any); ok {
			plan = extractQoderPlanName(orgMap)
		}
	}

	exceeded := qoderLookupBool(root, "isQuotaExceeded", "is_quota_exceeded", "quotaExceeded", "quota_exceeded", "exceeded") ||
		qoderLookupBool(payload, "isQuotaExceeded", "is_quota_exceeded", "quotaExceeded", "quota_exceeded", "exceeded")

	quotas := make([]QuotaWindowSnapshot, 0, 3)

	// 1. Primary plan quota (userQuota).
	primaryLabel := plan
	if primaryLabel == "" {
		primaryLabel = "Plan Credits"
	}
	if userQuotaRaw != nil {
		if win, ok := parseQoderQuotaBucket(userQuotaRaw, primaryLabel, true, exceeded); ok {
			quotas = append(quotas, win)
		}
	}

	// 2. Add-on credits (addOnQuota / add_on_quota).
	addOnRaw := qoderLookupAny(root, "addOnQuota", "add_on_quota", "addonQuota", "addon_quota")
	quotas = append(quotas, parseQoderQuotaBucketCollection(addOnRaw, "Add-on Credits")...)

	// 3. Organization resource packages (orgResourcePackage / org_resource_package).
	quotas = append(quotas, parseQoderQuotaBucketCollection(orgRaw, "Org Credits")...)

	// 4. Flat fallback when root itself directly holds total/used/remaining/percentage.
	if len(quotas) == 0 && userQuotaRaw == nil && addOnRaw == nil && orgRaw == nil {
		if win, ok := parseQoderQuotaBucket(root, primaryLabel, true, exceeded); ok {
			quotas = append(quotas, win)
		}
	}

	if len(quotas) == 0 && exceeded {
		quotas = append(quotas, QuotaWindowSnapshot{
			Label:   primaryLabel,
			UsedPct: 100,
			Unit:    "credits",
		})
	}

	if len(quotas) == 0 && plan == "" {
		if success, hasSuccess := payload["success"].(bool); hasSuccess && !success {
			return nil, errors.New("Qoder quota request rejected")
		}
		return nil, errors.New("Qoder quota response contained no quota data")
	}

	return &RuntimeQuotaSnapshot{
		Plan:     plan,
		Quotas:   quotas,
		Exceeded: exceeded,
	}, nil
}

func decodeQoderJSONObject(body []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func parseQoderQuotaBucketCollection(raw any, defaultLabel string) []QuotaWindowSnapshot {
	switch typed := raw.(type) {
	case map[string]any:
		if win, ok := parseQoderQuotaBucket(typed, defaultLabel, false, false); ok {
			return []QuotaWindowSnapshot{win}
		}
	case []any:
		out := make([]QuotaWindowSnapshot, 0, len(typed))
		for _, item := range typed {
			if m, ok := item.(map[string]any); ok {
				if win, valid := parseQoderQuotaBucket(m, defaultLabel, false, false); valid {
					out = append(out, win)
				}
			}
		}
		return out
	}
	return nil
}

func parseQoderQuotaBucket(raw map[string]any, defaultLabel string, isPrimary, parentExceeded bool) (QuotaWindowSnapshot, bool) {
	if len(raw) == 0 {
		return QuotaWindowSnapshot{}, false
	}
	metrics := raw
	if nested := qoderLookupMap(raw, "quota", "usage", "packageQuota", "package_quota"); len(nested) > 0 {
		if qoderLookupFloat(raw, "total", "totalQuota", "total_quota", "limit", "quota", "max", "amount", "allocated", "used", "usedQuota", "used_quota", "remaining", "remainingQuota", "remaining_quota", "percentage") == nil {
			metrics = nested
		}
	}

	total := qoderLookupNonNegativeFloat(metrics, "total", "totalQuota", "total_quota", "limit", "quota", "max", "amount", "allocated")
	used := qoderLookupNonNegativeFloat(metrics, "used", "usedQuota", "used_quota", "usage", "consumed")
	remaining := qoderLookupNonNegativeFloat(metrics, "remaining", "remainingQuota", "remaining_quota", "remain", "left", "available", "balance")
	percentage := qoderLookupFloat(metrics, "percentage", "usedPercentage", "used_percentage", "usedPct", "used_pct", "percent", "usagePercent", "usage_percent")
	ratio := qoderLookupFloat(metrics, "ratio")
	bucketExceeded := qoderLookupBool(metrics, "isQuotaExceeded", "is_quota_exceeded", "quotaExceeded", "quota_exceeded", "exceeded") ||
		qoderLookupBool(raw, "isQuotaExceeded", "is_quota_exceeded", "quotaExceeded", "quota_exceeded", "exceeded")

	if total != nil {
		if used != nil && remaining == nil {
			rem := max(0.0, *total-*used)
			remaining = &rem
		} else if remaining != nil && used == nil {
			u := max(0.0, *total-*remaining)
			used = &u
		}
	} else if used != nil && remaining != nil {
		tot := *used + *remaining
		total = &tot
	}

	hasPositive := (total != nil && *total > 0) ||
		(used != nil && *used > 0) ||
		(remaining != nil && *remaining > 0) ||
		(percentage != nil && *percentage > 0) ||
		(ratio != nil && *ratio > 0)

	if !hasPositive {
		if !isPrimary {
			return QuotaWindowSnapshot{}, false
		}
		if bucketExceeded || parentExceeded {
			// Preserve an exceeded primary bucket even when counts are zero/omitted.
		} else if percentage != nil && total == nil && used == nil && remaining == nil {
			// Explicit 0% percentage-only window.
		} else {
			return QuotaWindowSnapshot{}, false
		}
	}

	var usedPct float64
	switch {
	case total != nil && *total > 0 && used != nil:
		computed := clampQoderPct((*used / *total) * 100)
		if percentage != nil {
			rawPct := *percentage
			scaled := rawPct * 100
			if rawPct > 0 && rawPct <= 1 && math.Abs(scaled-computed) < math.Abs(rawPct-computed) {
				usedPct = clampQoderPct(scaled)
			} else {
				usedPct = clampQoderPct(rawPct)
			}
		} else if ratio != nil {
			if *ratio >= 0 && *ratio <= 1 {
				usedPct = clampQoderPct(*ratio * 100)
			} else {
				usedPct = clampQoderPct(*ratio)
			}
		} else {
			usedPct = computed
		}
	case percentage != nil:
		usedPct = clampQoderPct(*percentage)
	case ratio != nil:
		if *ratio >= 0 && *ratio <= 1 {
			usedPct = clampQoderPct(*ratio * 100)
		} else {
			usedPct = clampQoderPct(*ratio)
		}
	case bucketExceeded || (isPrimary && parentExceeded):
		usedPct = 100
	}

	unit := qoderLookupString(metrics, "unit", "quotaUnit", "quota_unit", "rateUnit", "rate_unit")
	if unit == "" {
		unit = qoderLookupString(raw, "unit", "quotaUnit", "quota_unit", "rateUnit", "rate_unit")
	}
	unit = normalizeQoderQuotaUnit(unit)

	resetRaw := qoderLookupAny(metrics,
		"resetAt", "reset_at", "nextResetAt", "next_reset_at",
		"resetTime", "reset_time", "nextResetTime", "next_reset_time",
		"expireAt", "expire_at", "expireTime", "expire_time",
		"expiresAt", "expires_at", "periodEnd", "period_end", "endTime", "end_time",
	)
	if resetRaw == nil {
		resetRaw = qoderLookupAny(raw,
			"resetAt", "reset_at", "nextResetAt", "next_reset_at",
			"resetTime", "reset_time", "nextResetTime", "next_reset_time",
			"expireAt", "expire_at", "expireTime", "expire_time",
			"expiresAt", "expires_at", "periodEnd", "period_end", "endTime", "end_time",
		)
	}
	resetAt := formatQoderResetTime(resetRaw)

	label := qoderLookupString(raw, "label", "name", "title", "packageName", "package_name", "displayName", "display_name")
	if label == "" {
		label = defaultLabel
	}

	return QuotaWindowSnapshot{
		Label:     label,
		Used:      used,
		Total:     total,
		Remaining: remaining,
		UsedPct:   usedPct,
		ResetAt:   resetAt,
		Unit:      unit,
	}, true
}

func extractQoderPlanName(m map[string]any) string {
	if len(m) == 0 {
		return ""
	}
	if name := qoderLookupString(m,
		"planName", "plan_name", "planTitle", "plan_title", "plan",
		"tierName", "tier_name", "tier",
		"subscriptionPlan", "subscription_plan",
		"packageName", "package_name",
		"userTier", "user_tier",
	); name != "" {
		return name
	}
	for _, nestedKey := range []string{"plan", "subscription", "membership", "account", "user"} {
		if nested := qoderLookupMap(m, nestedKey); len(nested) > 0 {
			if name := qoderLookupString(nested,
				"planName", "plan_name", "planTitle", "plan_title",
				"name", "title", "displayName", "display_name", "tier", "tierName", "tier_name", "label",
			); name != "" {
				return name
			}
		}
	}
	return ""
}

func normalizeQoderQuotaUnit(unit string) string {
	unit = strings.TrimSpace(unit)
	if unit == "" || strings.EqualFold(unit, "credit") || strings.EqualFold(unit, "credits") {
		return "credits"
	}
	return unit
}

func formatQoderResetTime(raw any) string {
	if raw == nil {
		return ""
	}
	switch typed := raw.(type) {
	case string:
		text := strings.TrimSpace(typed)
		if text == "" || text == "0" {
			return ""
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if parsed, err := time.Parse(layout, text); err == nil {
				return parsed.Local().Format("Jan 2, 15:04")
			}
		}
		if number, err := strconv.ParseInt(text, 10, 64); err == nil && number > 0 {
			return qoderUnixTime(number).Local().Format("Jan 2, 15:04")
		}
		return text
	case json.Number:
		if number, err := typed.Int64(); err == nil && number > 0 {
			return qoderUnixTime(number).Local().Format("Jan 2, 15:04")
		}
		if f, err := typed.Float64(); err == nil && f > 0 && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return qoderUnixTime(int64(f)).Local().Format("Jan 2, 15:04")
		}
	case float64:
		if typed > 0 && !math.IsNaN(typed) && !math.IsInf(typed, 0) {
			return qoderUnixTime(int64(typed)).Local().Format("Jan 2, 15:04")
		}
	case int64:
		if typed > 0 {
			return qoderUnixTime(typed).Local().Format("Jan 2, 15:04")
		}
	case int:
		if typed > 0 {
			return qoderUnixTime(int64(typed)).Local().Format("Jan 2, 15:04")
		}
	}
	return ""
}

func clampQoderPct(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func qoderLookupAny(m map[string]any, keys ...string) any {
	if len(m) == 0 {
		return nil
	}
	for _, key := range keys {
		if v, ok := m[key]; ok && v != nil {
			return v
		}
	}
	for _, key := range keys {
		for mk, mv := range m {
			if mv != nil && strings.EqualFold(mk, key) {
				return mv
			}
		}
	}
	return nil
}

func qoderLookupMap(m map[string]any, keys ...string) map[string]any {
	v := qoderLookupAny(m, keys...)
	out, _ := v.(map[string]any)
	return out
}

func qoderLookupString(m map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := m[key]; ok {
			if s, isStr := v.(string); isStr {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					return trimmed
				}
			}
		}
	}
	for _, key := range keys {
		for mk, mv := range m {
			if strings.EqualFold(mk, key) {
				if s, isStr := mv.(string); isStr {
					if trimmed := strings.TrimSpace(s); trimmed != "" {
						return trimmed
					}
				}
			}
		}
	}
	return ""
}

func qoderLookupBool(m map[string]any, keys ...string) bool {
	v := qoderLookupAny(m, keys...)
	switch typed := v.(type) {
	case bool:
		return typed
	case string:
		return strings.EqualFold(strings.TrimSpace(typed), "true")
	}
	return false
}

func qoderLookupNonNegativeFloat(m map[string]any, keys ...string) *float64 {
	v := qoderLookupFloat(m, keys...)
	if v == nil || *v < 0 {
		return nil
	}
	return v
}

func qoderLookupFloat(m map[string]any, keys ...string) *float64 {
	for _, key := range keys {
		if v, ok := m[key]; ok && v != nil {
			if f, valid := parseQoderNumber(v); valid {
				return &f
			}
		}
	}
	for _, key := range keys {
		for mk, mv := range m {
			if mv != nil && strings.EqualFold(mk, key) {
				if f, valid := parseQoderNumber(mv); valid {
					return &f
				}
			}
		}
	}
	return nil
}

func parseQoderNumber(v any) (float64, bool) {
	var f float64
	switch typed := v.(type) {
	case json.Number:
		parsed, err := typed.Float64()
		if err != nil {
			return 0, false
		}
		f = parsed
	case float64:
		f = typed
	case float32:
		f = float64(typed)
	case int:
		f = float64(typed)
	case int64:
		f = float64(typed)
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			return 0, false
		}
		parsed, err := strconv.ParseFloat(trimmed, 64)
		if err != nil {
			return 0, false
		}
		f = parsed
	default:
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}
