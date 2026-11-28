package cli

import (
	"context"
	"testing"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/models"
	"github.com/onionj/lili-agent/internal/services"
	"github.com/onionj/lili-agent/internal/types"
	"github.com/onionj/lili-agent/test/testutil"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupTestEnv(t *testing.T) *database.DB {
	db, err := testutil.SetupTestDB()
	require.NoError(t, err)

	err = testutil.ResetDBAndRunMigrations(db)
	require.NoError(t, err)

	// Create admin role
	_ = db.Roles.Create(context.Background(), &models.Role{
		Name:        "admin",
		Permissions: types.AllPermissions,
	})

	env := envs.NewEnv()
	cache := testutil.SetupTestCache()
	log := testutil.NewTestLogger()
	testUserService = services.NewUserService(db.Users, db.Roles, log, env, cache)
	testDB = db

	t.Cleanup(func() {
		testUserService = nil
		testDB = nil
		_ = db.Close(context.Background())
	})

	return db
}

func TestGetSystemAuthInfo(t *testing.T) {
	authInfo := getSystemAuthInfo()

	assert.Equal(t, "cli-system", authInfo.UserID)
	assert.Equal(t, "cli", authInfo.Username)
	assert.Contains(t, authInfo.Roles, "admin")
	assert.Equal(t, types.AllPermissions, authInfo.Permissions)
}

func TestCreateUserCmd(t *testing.T) {
	db := setupTestEnv(t)

	cmd := &cobra.Command{
		Use: "create",
		Run: createUser,
	}
	cmd.Flags().StringVarP(&username, "username", "u", "", "Username for the new user")
	cmd.Flags().StringVarP(&password, "password", "p", "", "Password for the new user")
	cmd.Flags().StringSliceVarP(&roles, "roles", "r", []string{}, "Roles for the new user")

	cmd.SetArgs([]string{"--username", "testuser", "--password", "password123", "--roles", "admin"})

	err := cmd.Execute()
	require.NoError(t, err)

	// Verify user was created
	user, err := db.Users.GetByUsername(context.Background(), "testuser")
	require.NoError(t, err)
	assert.Equal(t, "testuser", user.Username)
	assert.Contains(t, user.Roles, "admin")
	assert.True(t, user.IsActive)
}

func TestUpdateUserCmd(t *testing.T) {
	db := setupTestEnv(t)

	_, err := testutil.CreateTestUser(db, "updateuser", "oldpass", []string{"admin"})
	require.NoError(t, err)

	cmd := &cobra.Command{
		Use:  "update [username]",
		Args: cobra.ExactArgs(1),
		Run:  updateUser,
	}
	cmd.Flags().StringVarP(&password, "password", "p", "", "New password")
	cmd.Flags().StringVar(&displayName, "display-name", "", "New display name")
	cmd.Flags().StringSliceVarP(&roles, "roles", "r", []string{}, "New roles")
	cmd.Flags().StringVar(&isActive, "is-active", "", "Active status")

	cmd.SetArgs([]string{"updateuser", "--display-name", "Updated Name", "--is-active", "true"})

	err = cmd.Execute()
	require.NoError(t, err)

	user, err := db.Users.GetByUsername(context.Background(), "updateuser")
	require.NoError(t, err)
	assert.Equal(t, "Updated Name", user.DisplayName)
}
