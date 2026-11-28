package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
)

func TestSwaggerCredentials(t *testing.T) {
	for _, tc := range []struct {
		name, user, password, requestPassword string
		status                                int
	}{
		{name: "disabled by default", status: http.StatusNotFound},
		{"incorrect password", "docs-test", "test-specific-password", "incorrect", http.StatusUnauthorized},
		{"configured credentials", "docs-test", "test-specific-password", "test-specific-password", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			env := &envs.Env{
				DataDir: t.TempDir(), WorkspaceDir: t.TempDir(),
				SwaggerUser: tc.user, SwaggerPassword: tc.password,
			}
			db, err := database.New(ctx, filepath.Join(env.DataDir, "lili.db"))
			require.NoError(t, err)
			defer db.Close(ctx)
			log := logger.NewDefault()
			_, err = database.NewMigrationManager(db.SQL, log).RunMigrations(ctx, env)
			require.NoError(t, err)
			cache := database.NewCacheManager()
			defer cache.Close()

			s, err := New(env, db, cache, log, nil, true)
			require.NoError(t, err)
			req := httptest.NewRequest(http.MethodGet, "/docs/index.html", nil)
			req.SetBasicAuth(tc.user, tc.requestPassword)
			resp := httptest.NewRecorder()
			s.GetRouter().ServeHTTP(resp, req)
			require.Equal(t, tc.status, resp.Code)
		})
	}
}
