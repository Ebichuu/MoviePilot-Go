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

// Authenticate 对齐 V2 `Plex.authenticate`：
//  1. 通过 Plex.tv `/users/sign_in.json` 校验用户名/邮箱与密码，拿到账号 token 与规范用户名；
//  2. 使用该 token 访问当前 Plex 服务器根路径确认其确实拥有该服务器访问权限
//     （若直接访问被拒，再通过 `/api/v2/resources` 查找共享给该用户的对应 server accessToken 并二次校验）；
//  3. 返回 (token, resolvedUsername, ok, err)。账号密码不匹配或无服务器访问权限返回 ("", "", false, nil)。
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

	// Step 1: 与 V2 `PlexServer(self._host, account.authToken)` 一致，直接拿账号 token 访问本机 Plex 服务器。
	allowed, verifyErr := c.verifyServerAccess(ctx, userToken)
	if verifyErr != nil {
		return "", "", false, verifyErr
	}
	if allowed {
		return userToken, plexUsername, true, nil
	}

	// Step 2: 共享家庭成员/好友在 Plex.tv 登录后，需要拿对应服务器的共享 accessToken 访问目标服务器。
	sharedToken, foundShared, sharedErr := c.lookupSharedServerToken(ctx, userToken)
	if sharedErr != nil || !foundShared || sharedToken == "" {
		return "", "", false, sharedErr
	}
	allowed, verifyErr = c.verifyServerAccess(ctx, sharedToken)
	if verifyErr != nil || !allowed {
		return "", "", false, verifyErr
	}
	return sharedToken, plexUsername, true, nil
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

func (c *Client) lookupSharedServerToken(ctx context.Context, userToken string) (string, bool, error) {
	machineID, err := c.MachineIdentifier(ctx)
	if err != nil || strings.TrimSpace(machineID) == "" {
		return "", false, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.resourcesURL, nil)
	if err != nil {
		return "", false, nil
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Plex-Token", userToken)
	req.Header.Set("X-Plex-Product", "MoviePilot")
	req.Header.Set("X-Plex-Client-Identifier", "moviepilot-go")

	resp, err := c.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		return "", false, nil
	}
	defer func() { _ = resp.Body.Close() }()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxAuthResponseBytes))
	if readErr != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", false, nil
	}
	var resources []struct {
		ClientIdentifier string `json:"clientIdentifier"`
		AccessToken      string `json:"accessToken"`
		Provides         string `json:"provides"`
	}
	if err := json.Unmarshal(raw, &resources); err != nil {
		return "", false, nil
	}
	for _, res := range resources {
		if !strings.EqualFold(strings.TrimSpace(res.ClientIdentifier), machineID) {
			continue
		}
		if tok := strings.TrimSpace(res.AccessToken); tok != "" {
			return tok, true, nil
		}
	}
	return "", false, nil
}
