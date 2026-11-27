package guardian

import (
	"context"
	"net/http"
	"strings"
)

type overrideCtxKey struct{}

// OverrideMiddleware parses "X-Flag-Override: flag_a=val1,flag_b=val2" for local debugging.
func OverrideMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := r.Header.Get("X-Flag-Override")
		if raw == "" {
			next.ServeHTTP(w, r)
			return
		}
		overrides := make(map[string]string)
		for _, pair := range strings.Split(raw, ",") {
			kv := strings.SplitN(strings.TrimSpace(pair), "=", 2)
			if len(kv) == 2 && kv[0] != "" {
				overrides[kv[0]] = kv[1]
			}
		}
		ctx := context.WithValue(r.Context(), overrideCtxKey{}, overrides)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func OverrideFromContext(ctx context.Context, flagKey string) (string, bool) {
	overrides, ok := ctx.Value(overrideCtxKey{}).(map[string]string)
	if !ok {
		return "", false
	}
	val, exists := overrides[flagKey]
	return val, exists
}
