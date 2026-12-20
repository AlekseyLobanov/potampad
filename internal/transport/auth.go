package transport

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	roomCookie     = "potampad_room"
	cookieMode     = "cookie"
	bearerMode     = "bearer"
	csrfHeader     = "X-PotamPad-CSRF"
	noStore        = "no-store"
	maxTokenLength = 256
)

type credential struct {
	raw    string
	bearer bool
}

func readCredential(c *gin.Context) credential {
	if raw := c.GetHeader("Authorization"); raw != "" {
		scheme, token, _ := strings.Cut(raw, " ")
		if strings.EqualFold(scheme, bearerMode) && token != "" && len(token) <= maxTokenLength && !strings.ContainsAny(token, " \t") {
			return credential{raw: token, bearer: true}
		}
		return credential{}
	}
	token, err := c.Cookie(roomCookie)
	if err != nil || len(token) > maxTokenLength {
		return credential{}
	}
	return credential{raw: token}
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

func (h *roomHTTP) writeSessionCookie(c *gin.Context, alias, value string, expiry time.Time, remove bool) {
	cookie := &http.Cookie{
		Name: roomCookie, Value: value, Path: "/api/v1/rooms/" + alias,
		HttpOnly: true, Secure: true,
		SameSite: http.SameSiteStrictMode, Expires: expiry,
	}
	if remove {
		cookie.MaxAge = -1
	}
	http.SetCookie(c.Writer, cookie)
}
