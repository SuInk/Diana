// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package chatgpt

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"regexp"
	"unicode/utf8"
)

const maxRejectionBytes = 64 << 10

var (
	errAccessExpired = errors.New("ChatGPT 访问令牌已过期，请重新登录")
	errRevoked       = errors.New("ChatGPT 授权已撤销")
	errUnauthorized  = errors.New("ChatGPT 身份验证失败，请检查当前账户和方案授权")
	errClient        = errors.New("ChatGPT 客户端注册无效，请检查客户端配置")
	requestIDPattern = regexp.MustCompile(`^req_[a-zA-Z0-9]{1,64}$`)
)

// A direct HTTP 401 rejects the request before inference. Check the entire
// envelope, not just the SDK's unwrapped error: usage, output, a response
// object or any ambiguous data must veto a replay, even for an expiry code.
func unauthorized(resp *http.Response) error {
	if resp == nil || resp.StatusCode != http.StatusUnauthorized || resp.Body == nil {
		return errUnauthorized
	}
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return errUnauthorized
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxRejectionBytes+1))
	if err != nil || len(data) > maxRejectionBytes || !utf8.Valid(data) {
		return errUnauthorized
	}
	switch rejectionCode(data) {
	case "token_expired", "access_token_expired":
		return errAccessExpired
	case "token_revoked", "access_token_revoked":
		return errRevoked
	case "subscription_sharing_invalid_user":
		// Keep the support reference without forwarding upstream text or headers.
		if id := resp.Header.Get("X-Request-Id"); requestIDPattern.MatchString(id) {
			return fmt.Errorf("%w（subscription_sharing_invalid_user，%s）", errUnauthorized, id)
		}
		return fmt.Errorf("%w（subscription_sharing_invalid_user）", errUnauthorized)
	default:
		return errUnauthorized
	}
}

// Only a terminal refresh failure invalidates the saved grant. An access
// token expiring at the resource endpoint does not invalidate its refresh token.
func (s *Session) refreshFailure(p *profile, body io.Reader) error {
	data, err := io.ReadAll(io.LimitReader(body, maxRejectionBytes+1))
	var envelope struct {
		Error json.RawMessage `json:"error"`
	}
	if err != nil || len(data) > maxRejectionBytes || json.Unmarshal(data, &envelope) != nil {
		return errUnauthorized
	}
	var code string
	if json.Unmarshal(envelope.Error, &code) != nil {
		var detail struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(envelope.Error, &detail) != nil {
			return errUnauthorized
		}
		code = detail.Code
	}
	switch code {
	case "invalid_grant", "invalid_refresh_token", "token_expired", "refresh_token_expired",
		"refresh_token_invalidated", "refresh_token_reused":
		return s.endGrant(p)
	case "invalid_client":
		return errClient
	default:
		return errUnauthorized
	}
}

func (s *Session) endGrant(p *profile) error {
	if err := s.clearGrant(p); err != nil {
		return err
	}
	return errLogin
}

// A late rejection must not sign out an account that has since rotated or
// signed in again. Inference, unlike catalog listing, runs outside the lock.
func (s *Session) revokeIfCurrent(access planAccess) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.read()
	if err != nil {
		return err
	}
	if s.generation != access.generation || p.Subject != access.subject || p.Tokens.Access != access.token {
		return errLogin
	}
	return s.endGrant(&p)
}

// Accept exactly one error object with unique scalar fields. A normal map
// unmarshal would silently overwrite duplicate keys.
func rejectionCode(data []byte) string {
	d := json.NewDecoder(bytes.NewReader(data))
	take := func(want json.Token) bool {
		got, err := d.Token()
		return err == nil && got == want
	}
	if !take(json.Delim('{')) || !take("error") || !take(json.Delim('{')) {
		return ""
	}
	seen := make(map[string]bool)
	var code string
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok || seen[name] {
			return ""
		}
		seen[name] = true
		value, err := d.Token()
		text, scalar := value.(string)
		if err != nil || (!scalar && value != nil) {
			return ""
		}
		switch name {
		case "code":
			code = text
		case "message", "type", "param":
		default:
			return ""
		}
	}
	if !take(json.Delim('}')) || !take(json.Delim('}')) {
		return ""
	}
	if _, err := d.Token(); err != io.EOF {
		return ""
	}
	return code
}
