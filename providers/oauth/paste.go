package oauth

import (
	"fmt"
	"net/url"
	"strings"
)

// ParseAuthorizationInput（anthropic）：接受完整回调 URL / `code#state` / 裸 code。
func ParseAuthorizationInput(input string) (code, state string) {
	value := strings.TrimSpace(input)
	if value == "" {
		return "", ""
	}
	if parsed, err := url.Parse(value); err == nil && parsed.Scheme != "" && parsed.Query().Get("code") != "" {
		return parsed.Query().Get("code"), parsed.Query().Get("state")
	}
	if strings.Contains(value, "#") {
		parts := strings.SplitN(value, "#", 2)
		return parts[0], parts[1]
	}
	if strings.Contains(value, "code=") {
		if parsed, err := url.ParseQuery(value); err == nil {
			return parsed.Get("code"), parsed.Get("state")
		}
	}
	return value, ""
}

// OpenAIManualCallback 校验手工粘贴的必须是完整回调 URL（origin/path 匹配）。
func OpenAIManualCallback(input, redirectURI, expectedState string) (code, clientID string, err error) {
	parsed, err := url.Parse(strings.TrimSpace(input))
	if err != nil {
		return "", "", fmt.Errorf("Paste the full callback URL from the browser")
	}
	expected, _ := url.Parse(redirectURI)
	if parsed.Scheme != expected.Scheme || parsed.Host != expected.Host || parsed.Path != expected.Path {
		return "", "", fmt.Errorf("The pasted callback URL must start with %s", redirectURI)
	}
	if errParam := parsed.Query().Get("error"); errParam != "" {
		return "", "", fmt.Errorf("ChatGPT authorization failed: %s", errParam)
	}
	code = parsed.Query().Get("code")
	if code == "" {
		return "", "", fmt.Errorf("Missing authorization code")
	}
	state := parsed.Query().Get("state")
	if state == "" || state != expectedState {
		return "", "", fmt.Errorf("OAuth state mismatch")
	}
	clientID = strings.TrimSpace(parsed.Query().Get("client_id"))
	if clientID == "" {
		return "", "", fmt.Errorf("OpenAI OAuth registration callback did not contain an issued client ID")
	}
	return code, clientID, nil
}
