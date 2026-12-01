package proxy

import (
	"net/http"

	"github.com/Bayes-Cluster/Next-Hephaestus/internal/auth"
)

func StripAuthHeaders(r *http.Request) {
	r.Header.Del("Authorization")
	r.Header.Del("Proxy-Authorization")
	r.Header.Del("X-Heph-Git-Token")
	r.Header.Del("X-Heph-Git-Username")
	cookies := r.Cookies()
	r.Header.Del("Cookie")
	for _, c := range cookies {
		if c.Name != auth.SessionCookie && c.Name != auth.AppCookie && c.Name != auth.LoginCookie {
			r.AddCookie(c)
		}
	}
}
