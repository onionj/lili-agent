package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/models"
	"github.com/onionj/lili-agent/internal/types"
	"github.com/onionj/lili-agent/test/testutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUserFlow(t *testing.T) {
	ts, db, err := testutil.SetupTestServer()
	require.NoError(t, err)
	defer ts.Close()
	defer db.Close(context.Background())

	require.NoError(t, testutil.ResetDBAndRunMigrations(db))

	// Create roles for testing
	err = db.Roles.Create(context.Background(), &models.Role{
		Name:        "admin",
		Permissions: []types.Permission{types.PermissionRegisterUser, types.PermissionUpdateUser},
	})
	require.NoError(t, err)

	err = db.Roles.Create(context.Background(), &models.Role{
		Name: "full-admin",
		Permissions: []types.Permission{
			types.PermissionRegisterUser,
			types.PermissionGetOwnUser,
			types.PermissionUpdateUser,
			types.PermissionListUsers,
		},
	})
	require.NoError(t, err)

	err = db.Roles.Create(context.Background(), &models.Role{
		Name:        "user",
		Permissions: []types.Permission{},
	})
	require.NoError(t, err)

	adminUsername := "admin"
	adminPassword := "adminpass"
	_, err = testutil.CreateTestUser(db, adminUsername, adminPassword, []string{"admin"})
	require.NoError(t, err)

	fullAdminUsername := "fulladmin"
	fullAdminPassword := "fulladminpass"
	_, err = testutil.CreateTestUser(db, fullAdminUsername, fullAdminPassword, []string{"full-admin"})
	require.NoError(t, err)

	for i := 0; i < 15; i++ {
		_, err = testutil.CreateTestUser(db, fmt.Sprintf("testuser-%d", i), "password", []string{"user"})
		require.NoError(t, err)
	}
	_, err = testutil.CreateTestUser(db, "another-user", "password", []string{"user"})
	require.NoError(t, err)

	t.Run("CreateUser_Success", testCreateUser_Success(ts, db, adminUsername, adminPassword))
	t.Run("CreateUser_PermissionDenied", testCreateUser_PermissionDenied(ts, db))
	t.Run("CreateUser_InsufficientRolePermissions", testCreateUser_InsufficientRolePermissions(ts, db, adminUsername, adminPassword))
	t.Run("CreateUser_NonExistentRole", testCreateUser_NonExistentRole(ts, db, adminUsername, adminPassword))
	t.Run("Login_Success", testLogin_Success(ts, fullAdminUsername, fullAdminPassword))
	t.Run("Login_Failure", testLogin_Failure(ts))
	t.Run("UpdateUser_Success", testUpdateUser_Success(ts, db, fullAdminUsername, fullAdminPassword))
	t.Run("UpdateUser_PermissionError", testUpdateUser_PermissionError(ts, db, adminUsername, adminPassword))
	t.Run("UpdateUser_DuplicateUsername", testUpdateUser_DuplicateUsername(ts, db, fullAdminUsername, fullAdminPassword))
	t.Run("ListUsers_Success", testListUsers_Success(ts, db, fullAdminUsername, fullAdminPassword))
}

func testCreateUser_Success(ts *httptest.Server, db *database.DB, adminUsername, adminPassword string) func(t *testing.T) {
	return func(t *testing.T) {
		createUserReq := types.CreateUserRequest{
			Username: "testuser",
			Password: "testpassword-12",
			Roles:    []string{"user"},
		}
		reqBody, _ := json.Marshal(createUserReq)
		req, _ := http.NewRequest("POST", ts.URL+"/api/v1/users/register", bytes.NewBuffer(reqBody))
		testutil.Authorize(req, ts.URL, adminUsername, adminPassword)

		client := &http.Client{}
		resp, err := client.Do(req)
		assert.NoError(t, err)
		defer resp.Body.Close()

		assert.Equal(t, http.StatusCreated, resp.StatusCode)

		var response types.APIResponse[models.User]
		err = json.NewDecoder(resp.Body).Decode(&response)
		assert.NoError(t, err)
		assert.Equal(t, createUserReq.Username, response.Data.Username)

		user, err := db.Users.GetByUsername(context.Background(), createUserReq.Username)
		assert.NoError(t, err)
		assert.Equal(t, createUserReq.Username, user.Username)
	}
}

func testCreateUser_PermissionDenied(ts *httptest.Server, db *database.DB) func(t *testing.T) {
	return func(t *testing.T) {
		regularUsername := "regularuser"
		regularPassword := "regularpass"
		_, err := testutil.CreateTestUser(db, regularUsername, regularPassword, []string{"user"})
		assert.NoError(t, err)

		createUserReq := types.CreateUserRequest{
			Username: "anotheruser",
			Password: "anotherpassword1",
			Roles:    []string{"admin"},
		}
		reqBody, _ := json.Marshal(createUserReq)
		req, _ := http.NewRequest("POST", ts.URL+"/api/v1/users/register", bytes.NewBuffer(reqBody))
		testutil.Authorize(req, ts.URL, regularUsername, regularPassword)

		client := &http.Client{}
		resp, err := client.Do(req)
		assert.NoError(t, err)
		defer resp.Body.Close()

		assert.Equal(t, http.StatusForbidden, resp.StatusCode)
	}
}

func testCreateUser_InsufficientRolePermissions(ts *httptest.Server, db *database.DB, adminUsername, adminPassword string) func(t *testing.T) {
	return func(t *testing.T) {
		createUserReq := types.CreateUserRequest{
			Username: "anotheruser2",
			Password: "anotherpassword1",
			Roles:    []string{"full-admin"},
		}
		reqBody, _ := json.Marshal(createUserReq)
		req, _ := http.NewRequest("POST", ts.URL+"/api/v1/users/register", bytes.NewBuffer(reqBody))
		testutil.Authorize(req, ts.URL, adminUsername, adminPassword)

		client := &http.Client{}
		resp, err := client.Do(req)
		assert.NoError(t, err)
		defer resp.Body.Close()

		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	}
}

func testCreateUser_NonExistentRole(ts *httptest.Server, db *database.DB, adminUsername, adminPassword string) func(t *testing.T) {
	return func(t *testing.T) {
		createUserReq := types.CreateUserRequest{
			Username: "userwithinvalidrole",
			Password: "password-long-1",
			Roles:    []string{"nonexistentrole"},
		}
		reqBody, _ := json.Marshal(createUserReq)
		req, _ := http.NewRequest("POST", ts.URL+"/api/v1/users/register", bytes.NewBuffer(reqBody))
		testutil.Authorize(req, ts.URL, adminUsername, adminPassword)

		client := &http.Client{}
		resp, err := client.Do(req)
		assert.NoError(t, err)
		defer resp.Body.Close()

		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)

		var response types.APIResponse[any]
		err = json.NewDecoder(resp.Body).Decode(&response)
		assert.NoError(t, err)

		data, ok := response.Data.(map[string]any)
		assert.True(t, ok)
		assert.Contains(t, data["error"], "role nonexistentrole does not exist")
	}
}

func testUpdateUser_Success(ts *httptest.Server, db *database.DB, adminUsername, adminPassword string) func(t *testing.T) {
	return func(t *testing.T) {
		user, err := testutil.CreateTestUser(db, "tobeupdated", "password", []string{"user"})
		assert.NoError(t, err)

		newUsername := "updateduser"
		updateUserReq := types.UpdateUserRequest{
			Username: &newUsername,
			Roles:    []string{"admin"},
		}
		reqBody, _ := json.Marshal(updateUserReq)
		req, _ := http.NewRequest("PUT", ts.URL+"/api/v1/users/"+user.ID, bytes.NewBuffer(reqBody))
		testutil.Authorize(req, ts.URL, adminUsername, adminPassword)

		client := &http.Client{}
		resp, err := client.Do(req)
		assert.NoError(t, err)
		defer resp.Body.Close()

		assert.Equal(t, http.StatusOK, resp.StatusCode)

		var response types.APIResponse[models.User]
		err = json.NewDecoder(resp.Body).Decode(&response)
		assert.NoError(t, err)
		assert.Equal(t, newUsername, response.Data.Username)
		assert.Equal(t, []string{"admin"}, response.Data.Roles)

		updatedUser, err := db.Users.GetByID(context.Background(), user.ID)
		assert.NoError(t, err)
		assert.Equal(t, newUsername, updatedUser.Username)
		assert.Equal(t, []string{"admin"}, updatedUser.Roles)
	}
}

func testUpdateUser_PermissionError(ts *httptest.Server, db *database.DB, adminUsername, adminPassword string) func(t *testing.T) {
	return func(t *testing.T) {
		user, err := testutil.CreateTestUser(db, "tobeupdated2", "password", []string{"user"})
		assert.NoError(t, err)

		updateUserReq := types.UpdateUserRequest{
			Roles: []string{"full-admin"},
		}
		reqBody, _ := json.Marshal(updateUserReq)
		req, _ := http.NewRequest("PUT", ts.URL+"/api/v1/users/"+user.ID, bytes.NewBuffer(reqBody))
		testutil.Authorize(req, ts.URL, adminUsername, adminPassword)

		client := &http.Client{}
		resp, err := client.Do(req)
		assert.NoError(t, err)
		defer resp.Body.Close()

		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	}
}

func testUpdateUser_DuplicateUsername(ts *httptest.Server, db *database.DB, adminUsername, adminPassword string) func(t *testing.T) {
	return func(t *testing.T) {
		userToUpdate, err := testutil.CreateTestUser(db, "tobeupdated3", "password", []string{"user"})
		assert.NoError(t, err)
		_, err = testutil.CreateTestUser(db, "existinguser", "password", []string{"user"})
		assert.NoError(t, err)

		duplicateUsername := "existinguser"
		updateUserReq := types.UpdateUserRequest{
			Username: &duplicateUsername,
		}
		reqBody, _ := json.Marshal(updateUserReq)
		req, _ := http.NewRequest("PUT", ts.URL+"/api/v1/users/"+userToUpdate.ID, bytes.NewBuffer(reqBody))
		testutil.Authorize(req, ts.URL, adminUsername, adminPassword)

		client := &http.Client{}
		resp, err := client.Do(req)
		assert.NoError(t, err)
		defer resp.Body.Close()

		assert.Equal(t, http.StatusConflict, resp.StatusCode)
	}
}

func testListUsers_Success(ts *httptest.Server, db *database.DB, adminUsername, adminPassword string) func(t *testing.T) {
	return func(t *testing.T) {
		t.Run("NoParams", func(t *testing.T) {
			req, _ := http.NewRequest("GET", ts.URL+"/api/v1/users", nil)
			testutil.Authorize(req, ts.URL, adminUsername, adminPassword)

			client := &http.Client{}
			resp, err := client.Do(req)
			assert.NoError(t, err)
			defer resp.Body.Close()

			assert.Equal(t, http.StatusOK, resp.StatusCode)

			var response types.APIResponse[types.UserListResponse]
			err = json.NewDecoder(resp.Body).Decode(&response)
			assert.NoError(t, err)
			assert.Equal(t, 10, len(response.Data.Users))
			assert.Equal(t, 1, response.Data.Page)
		})

		t.Run("Pagination", func(t *testing.T) {
			req, _ := http.NewRequest("GET", ts.URL+"/api/v1/users?page=2&per_page=5", nil)
			testutil.Authorize(req, ts.URL, adminUsername, adminPassword)

			client := &http.Client{}
			resp, err := client.Do(req)
			assert.NoError(t, err)
			defer resp.Body.Close()

			assert.Equal(t, http.StatusOK, resp.StatusCode)

			var response types.APIResponse[types.UserListResponse]
			err = json.NewDecoder(resp.Body).Decode(&response)
			assert.NoError(t, err)
			assert.LessOrEqual(t, 18, int(response.Data.Total))
			assert.Equal(t, 5, len(response.Data.Users))
			assert.Equal(t, 2, response.Data.Page)
		})

		t.Run("Filter", func(t *testing.T) {
			req, _ := http.NewRequest("GET", ts.URL+"/api/v1/users?username=testuser-", nil)
			testutil.Authorize(req, ts.URL, adminUsername, adminPassword)

			client := &http.Client{}
			resp, err := client.Do(req)
			assert.NoError(t, err)
			defer resp.Body.Close()

			assert.Equal(t, http.StatusOK, resp.StatusCode)

			var response types.APIResponse[types.UserListResponse]
			err = json.NewDecoder(resp.Body).Decode(&response)
			assert.NoError(t, err)
			assert.Equal(t, 15, int(response.Data.Total))
		})
	}
}

func testLogin_Success(ts *httptest.Server, username, password string) func(t *testing.T) {
	return func(t *testing.T) {
		req, _ := http.NewRequest("GET", ts.URL+"/api/v1/users/own", nil)
		testutil.Authorize(req, ts.URL, username, password)

		client := &http.Client{}
		resp, err := client.Do(req)
		assert.NoError(t, err)
		defer resp.Body.Close()

		assert.Equal(t, http.StatusOK, resp.StatusCode)
	}
}

func testLogin_Failure(ts *httptest.Server) func(t *testing.T) {
	return func(t *testing.T) {
		req, _ := http.NewRequest("GET", ts.URL+"/api/v1/users/own", nil)
		testutil.Authorize(req, ts.URL, "admin", "wrongpassword")

		client := &http.Client{}
		resp, err := client.Do(req)
		assert.NoError(t, err)
		defer resp.Body.Close()

		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	}
}
