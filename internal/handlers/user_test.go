package handlers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/onionj/lili-agent/internal/handlers"
	"github.com/onionj/lili-agent/internal/middleware"
	"github.com/onionj/lili-agent/internal/services"
	"github.com/onionj/lili-agent/internal/types"
	"github.com/onionj/lili-agent/test/testutil"
	"github.com/stretchr/testify/require"
)

func TestListUsersRejectsInvalidPagination(t *testing.T) {
	db, err := testutil.SetupTestDB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	require.NoError(t, testutil.ResetDBAndRunMigrations(db))
	log := testutil.NewTestLogger()
	service := services.NewUserService(db.Users, db.Roles, log, nil, nil)
	handler := handlers.NewUserHandler(service, log)
	router := gin.New()
	router.GET("/users", handler.ListUsers)

	for _, query := range []string{"page=next", "per_page=-5"} {
		t.Run(query, func(t *testing.T) {
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/users?"+query, nil))
			require.Equal(t, http.StatusBadRequest, response.Code)
		})
	}
}

func TestUpdateUserRejectsUnknownRoles(t *testing.T) {
	db, err := testutil.SetupTestDB()
	require.NoError(t, err)
	ctx := context.Background()
	t.Cleanup(func() { _ = db.Close(ctx) })
	require.NoError(t, testutil.ResetDBAndRunMigrations(db))
	user, err := testutil.CreateTestUser(db, "role-test-user", "test-password", []string{"admin"})
	require.NoError(t, err)

	log := testutil.NewTestLogger()
	handler := handlers.NewUserHandler(services.NewUserService(db.Users, db.Roles, log, nil, nil), log)
	router := gin.New()
	handler.RegisterRoutes(router.Group("/api/v1"), middleware.RequirePermission, func(c *gin.Context) {
		c.Set(string(types.ContextKeyAuthInfo), &types.AuthInfo{Permissions: types.AllPermissions})
		c.Next()
	})

	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPut, "/api/v1/users/"+user.ID, strings.NewReader(`{"roles":["missing-role"]}`))
	request.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(response, request)
	require.Equal(t, http.StatusBadRequest, response.Code)
	stored, err := db.Users.GetByID(ctx, user.ID)
	require.NoError(t, err)
	require.Equal(t, []string{"admin"}, stored.Roles)
}
