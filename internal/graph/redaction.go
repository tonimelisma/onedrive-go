package graph

import (
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
)

// sensitiveKeys are the JSON keys whose values are credentials, in any case.
const sensitiveKeys = `(?i:access_token|authorization|client_secret|device_code|downloadurl|` +
	`id_token|notificationurl|refresh_token|uploadurl)`

var (
	bearerTokenPattern      = regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]+`)
	sensitiveJSONKeyPattern = regexp.MustCompile(`^` + sensitiveKeys + `$`)
	// sensitiveJSONPairPattern is a sensitive key and its value in a text that
	// is no JSON document, such as a body cut off in the middle, maybe in the
	// value. An escaped quote is part of the value.
	sensitiveJSONPairPattern = regexp.MustCompile(`("?` + sensitiveKeys + `"?\s*:\s*")(?s:[^"\\]|\\.?)+`)
	urlPattern               = regexp.MustCompile(`https://[^\s"'<>]+`)
	// sharePathPattern is the encoded sharing link in a shares API path.
	sharePathPattern = regexp.MustCompile(`(/shares/)u![^/?\s]+`)
)

const (
	// websocketSecureScheme is the scheme the Socket.IO notification URL
	// carries once observation has rewritten it for the websocket dial.
	websocketSecureScheme = "wss"
	// socketIONotificationTokenQueryKey names the query parameter that holds
	// the Socket.IO notification URL's credential.
	socketIONotificationTokenQueryKey = "snthgk"
	// socketIONotificationWebsocketPath is the path observation gives the
	// notification URL when dialing it.
	socketIONotificationWebsocketPath = "/socket.io"
)

// sanitizeGraphErrorText redacts the credentials a Graph answer can echo
// back. In a text that is a JSON document it replaces the values of sensitive
// keys and, in every string, bearer tokens and sensitive URLs; in any other
// text, the same keys' quoted values, bearer tokens and sensitive URLs. Every
// text an error answer brings (its codes, message and body) passes through it
// before anything prints or logs it.
func sanitizeGraphErrorText(raw string) string {
	if raw == "" {
		return ""
	}

	if sanitized, ok := sanitizeGraphErrorJSON(raw); ok {
		return redactSensitiveURLs(sanitized)
	}

	redacted := bearerTokenPattern.ReplaceAllString(raw, "Bearer [REDACTED]")
	redacted = sensitiveJSONPairPattern.ReplaceAllString(redacted, `${1}[REDACTED]`)

	return redactSensitiveURLs(redacted)
}

// sanitizeGraphErrorTexts sanitizes each text of a list, keeping its order;
// nil stays nil.
func sanitizeGraphErrorTexts(raw []string) []string {
	if raw == nil {
		return nil
	}

	sanitized := make([]string, len(raw))
	for i := range raw {
		sanitized[i] = sanitizeGraphErrorText(raw[i])
	}

	return sanitized
}

func sanitizeGraphErrorJSON(raw string) (string, bool) {
	var decoded any
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		return "", false
	}

	sanitized := sanitizeJSONValue(decoded)
	body, err := json.Marshal(sanitized)
	if err != nil {
		return "", false
	}

	return string(body), true
}

func sanitizeJSONValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		sanitized := make(map[string]any, len(typed))
		for key, child := range typed {
			if sensitiveJSONKeyPattern.MatchString(key) {
				sanitized[key] = "[REDACTED]"
				continue
			}

			sanitized[key] = sanitizeJSONValue(child)
		}

		return sanitized
	case []any:
		sanitized := make([]any, len(typed))
		for i := range typed {
			sanitized[i] = sanitizeJSONValue(typed[i])
		}

		return sanitized
	case string:
		return sanitizeGraphErrorString(typed)
	default:
		return value
	}
}

func sanitizeGraphErrorString(raw string) string {
	redacted := bearerTokenPattern.ReplaceAllString(raw, "Bearer [REDACTED]")
	redacted = redactSensitiveURLs(redacted)

	return redacted
}

func redactSensitiveURLs(raw string) string {
	return urlPattern.ReplaceAllStringFunc(raw, func(candidate string) string {
		trimmed, suffix := trimTrailingURLPunctuation(candidate)
		if !isSensitiveURL(trimmed) {
			return candidate
		}

		return "[REDACTED_URL]" + suffix
	})
}

func trimTrailingURLPunctuation(raw string) (string, string) {
	trimmed := strings.TrimRight(raw, ".,);]")
	return trimmed, raw[len(trimmed):]
}

func isSensitiveURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}

	// wss is the websocket spelling of the same Socket.IO notification URL.
	if parsed.Scheme != httpsScheme && parsed.Scheme != websocketSecureScheme {
		return false
	}

	hostname := parsed.Hostname()
	if hostname == "" {
		return false
	}

	// livefilestore.com served content URLs before the hosts the client
	// accepts today; one in an error body is still a credential.
	if matchesAllowedHost(hostname, append(preAuthContentHosts(), "livefilestore.com")...) {
		return true
	}
	if matchesAllowedHost(hostname, socketIONotificationHost) {
		return isSocketIONotificationURL(parsed)
	}

	if matchesAllowedHost(hostname, graphAPIHosts()...) && strings.Contains(strings.ToLower(parsed.Path), "/operations/") {
		return true
	}

	queryKeys := []string{
		"access_token",
		"authkey",
		"sig",
		socketIONotificationTokenQueryKey,
		"tempauth",
		"token",
	}
	query := parsed.Query()
	for _, key := range queryKeys {
		if query.Has(key) {
			return true
		}
	}

	return false
}

// isSocketIONotificationURL recognizes the Socket.IO notification URL on an
// svc.ms host in both of its spellings: the /callback URL Graph returns and
// the /socket.io websocket URL the dial rewrites it to. Either carries the
// credential in its snthgk query parameter, so a bare snthgk counts too.
func isSocketIONotificationURL(parsed *url.URL) bool {
	path := strings.ToLower(parsed.Path)
	if strings.Contains(path, "/callback") || strings.Contains(path, socketIONotificationWebsocketPath) {
		return true
	}

	return parsed.Query().Has(socketIONotificationTokenQueryKey)
}

// redactURLError scrubs the request URL that net/http embeds in a *url.Error
// when that URL carries a credential. Only the scheme and host survive, which
// is enough to tell a user which service failed.
//
// It edits the *url.Error in place, so it must run on the error as the HTTP
// client returned it, before anything wraps it: fmt.Errorf captures the
// wrapped text at wrap time, and a later scrub no longer reaches it
// (TestRedactURLError_MustRunBeforeWrapping).
func redactURLError(err error) error {
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		return err
	}
	if !isSensitiveURL(urlErr.URL) {
		urlErr.URL = redactShareLink(urlErr.URL)

		return err
	}

	redacted := "[REDACTED_URL]"
	if parsed, parseErr := url.Parse(urlErr.URL); parseErr == nil && parsed.Host != "" {
		redacted = parsed.Scheme + "://" + parsed.Host + "/[REDACTED]"
	}

	urlErr.URL = redacted

	return err
}

// redactShareLink returns a Graph URL or path as logs and errors may name it.
// A shares API path holds the sharing link in an encoding anybody can undo,
// and a link made for anyone opens its item for whoever has it.
func redactShareLink(target string) string {
	return sharePathPattern.ReplaceAllString(target, "${1}[REDACTED]")
}
