package testutil

import (
	"net/http"
	"net/http/httptest"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/server"
	"github.com/onionj/lili-agent/pkg/httpclient"
)

// SetupTestServer starts a new in-memory httptest.Server with SQLite and Cache
func SetupTestServer() (*httptest.Server, *database.DB, error) {
	env := envs.NewEnv()

	db, err := SetupTestDB()
	if err != nil {
		return nil, nil, err
	}

	cache := SetupTestCache()
	log := NewTestLogger()

	httpClient, err := httpclient.NewClient(&http.Client{}, log)
	if err != nil {
		return nil, nil, err
	}

	s, err := server.New(env, db, cache, log, httpClient, true)
	if err != nil {
		return nil, nil, err
	}

	return httptest.NewServer(s.GetRouter()), db, nil
}
