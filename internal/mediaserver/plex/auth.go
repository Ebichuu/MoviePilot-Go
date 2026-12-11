package plex

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const maxAuthResponseBytes = 1 << 20

// Authenticate 严格对齐 V2 `Plex.authenticate`（app/modules/plex/plex.py:66-85）：
//  1. 通过 Plex.tv `/users/sign_in.json` 校验用户名/邮箱与密码，拿到账号自己的 authToken 与规范用户名；
//  2. 直接用该账号令牌访问当前 Plex 服务器根路径确认连接成功（对应 V2 `PlexServer(self._host, account.authToken)`）；
//  3. 不再额外查询 `/api/v2/resources` 放行共享令牌；直连失败则返回 ("", "", false, nil)。
func (c *Client) Authenticate(ctx context.Context, username, password string) (string, string, bool, error) {
	if c == nil || c.client == nil || ctx == nil {
		return "", "", false, &Error{Code: ErrorCodeInvalidArgument}
	}
	if err := ctx.Err(); err != nil {
		return "", "", false, err
	}
	login := strings.TrimSpace(username)
	if login == "" || password == "" {
		return "", "", false, nil
	}

	userToken, plexUsername, signedIn, err := c.signInPlexTV(ctx, login, password)
	if err != nil || !signedIn {
		return "", "", false, err
	}
	if plexUsername == "" {
		plexUsername = login
	}

	allowed, verifyErr := c.verifyServerAccess(ctx, userToken)
	if verifyErr != nil || !allowed {
		return "", "", false, verifyErr
	}
	return userToken, plexUsername, true, nil
}

func (c *Client) signInPlexTV(ctx context.Context, login, password string) (string, string, bool, error) {
	form := url.Values{}
	form.Set("user[login]", login)
	form.Set("user[password]", password)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.signInURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", "", false, &Error{Code: ErrorCodeInvalidArgument, cause: err}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Plex-Product", "MoviePilot")
	req.Header.Set("X-Plex-Version", "2.0")
	req.Header.Set("X-Plex-Client-Identifier", "moviepilot-go")

	resp, err := c.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", "", false, ctx.Err()
		}
		return "", "", false, &Error{Code: ErrorCodeTransport, cause: err}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxAuthResponseBytes))
	if readErr != nil {
		return "", "", false, &Error{Code: ErrorCodeTransport, cause: readErr}
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnprocessableEntity {
		return "", "", false, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", false, &Error{Code: ErrorCodeHTTPStatus, StatusCode: resp.StatusCode}
	}

	var payload struct {
		User struct {
			Username            string `json:"username"`
			Title               string `json:"title"`
			AuthToken           string `json:"authToken"`
			AuthenticationToken string `json:"authentication_token"`
		} `json:"user"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", "", false, &Error{Code: ErrorCodeInvalidResponse, cause: err}
	}
	token := strings.TrimSpace(payload.User.AuthToken)
	if token == "" {
		token = strings.TrimSpace(payload.User.AuthenticationToken)
	}
	if token == "" {
		return "", "", false, nil
	}
	resolvedName := strings.TrimSpace(payload.User.Username)
	if resolvedName == "" {
		resolvedName = strings.TrimSpace(payload.User.Title)
	}
	return token, resolvedName, true, nil
}

func (c *Client) verifyServerAccess(ctx context.Context, userToken string) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint("/"), nil)
	if err != nil {
		return false, &Error{Code: ErrorCodeInvalidArgument, cause: err}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Plex-Token", userToken)
	req.Header.Set("X-Plex-Product", "MoviePilot")
	req.Header.Set("X-Plex-Client-Identifier", "moviepilot-go")

	resp, err := c.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, &Error{Code: ErrorCodeTransport, cause: err}
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return false, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, &Error{Code: ErrorCodeHTTPStatus, StatusCode: resp.StatusCode}
	}
	return true, nil
}
