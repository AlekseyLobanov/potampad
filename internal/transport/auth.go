package transport

import (
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	roomCookie     = "potampad_room"
	reviewCookie   = "potampad_review"
	cookieMode     = "cookie"
	bearerMode     = "bearer"
	csrfHeader     = "X-PotamPad-CSRF"
	noStore        = "no-store"
	maxTokenLength = 256
)

type credential struct {
	raw    string
	bearer bool
	cookie string
}

func readCredential(c *gin.Context) credential {
	if raw := c.GetHeader("Authorization"); raw != "" {
		scheme, token, _ := strings.Cut(raw, " ")
		if strings.EqualFold(scheme, bearerMode) && token != "" && len(token) <= maxTokenLength && !strings.ContainsAny(token, " \t") {
			return credential{raw: token, bearer: true}
		}
		return credential{}
	}
	for _, name := range []string{reviewCookie, roomCookie} {
		if token, err := c.Cookie(name); err == nil && len(token) <= maxTokenLength {
			return credential{raw: token, cookie: name}
		}
	}
	return credential{cookie: roomCookie}
}

func requestCredential(c *gin.Context, want string) credential {
	credential := readCredential(c)
	if credential.bearer != (want == bearerMode) {
		credential.raw = ""
	}
	return credential
}

func (h *roomHTTP) allowMutation(c *gin.Context, bearer bool) bool {
	origin := c.GetHeader("Origin")
	if bearer && origin == "" {
		return true
	}
	if !sameOrigin(origin, h.origin) {
		writeAPIError(c, http.StatusForbidden, "invalid_origin", "Origin does not match the public URL")
		return false
	}
	if c.GetHeader(csrfHeader) != "1" {
		writeAPIError(c, http.StatusForbidden, "csrf_required", "CSRF header is required")
		return false
	}
	return true
}

func sameOrigin(origin string, public *url.URL) bool {
	got, err := url.Parse(origin)
	return err == nil && public != nil && got.Host != "" && got.User == nil && got.Path == "" && got.RawQuery == "" &&
		got.Fragment == "" && got.Scheme == public.Scheme && strings.EqualFold(got.Hostname(), public.Hostname()) &&
		originPort(got) == originPort(public)
}

func originPort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

func (h *roomHTTP) writeSessionCookie(c *gin.Context, alias, value string, expiry time.Time) {
	h.writeRoomCookie(c, roomCookie, alias, value, expiry, false)
}

func (h *roomHTTP) writeRoomCookie(c *gin.Context, name, alias, value string, expiry time.Time, remove bool) {
	h.writeCookie(c, name, "/api/v1/rooms/"+alias, value, expiry, remove)
}

func (h *roomHTTP) writeCookie(c *gin.Context, name, path, value string, expiry time.Time, remove bool) {
	//nolint:gosec // G124: Secure is disabled only for an explicitly opted-in HTTP public origin.
	cookie := &http.Cookie{
		Name: name, Value: value, Path: path,
		HttpOnly: true, Secure: !h.insecureCookies,
		SameSite: http.SameSiteStrictMode, Expires: expiry,
	}
	if remove {
		cookie.MaxAge = -1
	}
	http.SetCookie(c.Writer, cookie)
}

func validBrowserID(value string) bool {
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' {
		return false
	}
	decoded, err := hex.DecodeString(strings.ReplaceAll(value, "-", ""))
	return err == nil && len(decoded) == 16
}
