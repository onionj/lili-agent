package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/pkg/logger"
	"github.com/stretchr/testify/require"
)

func TestFileToolAccessModeWiring(t *testing.T) {
	t.Setenv("LILI_ACCESS_MODE", "host")
	require.Equal(t, "host", envs.NewEnv().AccessMode)
	for _, mode := range []string{"host", "isolated", "", "mistyped"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			data := t.TempDir()
			env := &envs.Env{
				AccessMode:   mode,
				DataDir:      data,
				WorkspaceDir: filepath.Join(data, "workspace"),
				JWTSecret:    "test-only-signing-key-at-least-32-bytes",
			}
			db, err := database.New(ctx, filepath.Join(data, "lili.db"))
			require.NoError(t, err)
			defer db.Close(ctx)
			log := logger.NewDefault()
			_, err = database.NewMigrationManager(db.SQL, log).RunMigrations(ctx, env)
			require.NoError(t, err)
			cache := database.NewCacheManager()
			defer cache.Close()
			s, err := New(env, db, cache, log, true)
			if mode == "mistyped" {
				require.ErrorContains(t, err, "LILI_ACCESS_MODE must be isolated or host")
				return
			}
			require.NoError(t, err)
			fileOps, ok := s.agent.GetToolsRegistry().Get("file_ops")
			require.True(t, ok)
			file := filepath.Join(t.TempDir(), "fixture.txt")
			require.NoError(t, os.WriteFile(file, []byte("external fixture"), 0600))
			args, err := json.Marshal(map[string]string{"action": "read", "path": file})
			require.NoError(t, err)
			output, err := fileOps.Execute(ctx, args)
			if mode == "host" {
				require.NoError(t, err)
				require.Equal(t, "external fixture", output.(map[string]any)["content"])
			} else {
				require.ErrorContains(t, err, "outside workspace")
			}
		})
	}
}
