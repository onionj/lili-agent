package cli

import (
	"context"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"

	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/database"
	"github.com/onionj/lili-agent/internal/services"
	"github.com/onionj/lili-agent/internal/types"
	"github.com/onionj/lili-agent/pkg/logger"

	"github.com/spf13/cobra"
)

var (
	username, password string
	displayName        string
	roles              []string
	page, perPage      int
	isActive           string

	// For testing: inject dependencies
	testUserService *services.UserService
	testDB          *database.DB
)

func fatalf(format string, args ...any) {
	fmt.Printf(format+"\n", args...)
	os.Exit(1)
}

func init() {
	userCmd.AddCommand(createUserCmd, updateUserCmd, listUsersCmd)

	// Flags for create user
	createUserCmd.Flags().StringVarP(&username, "username", "u", "", "Username for the new user")
	createUserCmd.Flags().StringVarP(&password, "password", "p", "", "Password for the new user")
	createUserCmd.Flags().StringVar(&displayName, "display-name", "", "Display name shown in panels")
	createUserCmd.Flags().StringSliceVarP(&roles, "roles", "r", []string{}, "Roles for the new user")
	_ = createUserCmd.MarkFlagRequired("username")
	_ = createUserCmd.MarkFlagRequired("password")
	_ = createUserCmd.MarkFlagRequired("roles")

	// Flags for update user
	updateUserCmd.Flags().StringVarP(&password, "password", "p", "", "New password for the user")
	updateUserCmd.Flags().StringVar(&displayName, "display-name", "", "New display name shown in panels")
	updateUserCmd.Flags().StringSliceVarP(&roles, "roles", "r", []string{}, "New roles for the user")
	updateUserCmd.Flags().StringVar(&isActive, "is-active", "", "Set user active status (true/false)")

	// Flags for list users
	listUsersCmd.Flags().IntVar(&page, "page", 1, "Page number for pagination")
	listUsersCmd.Flags().IntVar(&perPage, "per-page", 10, "Number of items per page")
	listUsersCmd.Flags().StringVar(&username, "username", "", "Filter by username")
}

var userCmd = &cobra.Command{
	Use:   "user",
	Args:  cobra.NoArgs,
	Short: "Manage users",
	Run: func(cmd *cobra.Command, args []string) {
		_ = cmd.Help()
	},
}

var createUserCmd = &cobra.Command{
	Use:   "create",
	Args:  cobra.NoArgs,
	Short: "Create a new user",
	Run:   createUser,
}

var updateUserCmd = &cobra.Command{
	Use:   "update [username]",
	Short: "Update an existing user",
	Args:  cobra.ExactArgs(1),
	Run:   updateUser,
}

var listUsersCmd = &cobra.Command{
	Use:   "list",
	Args:  cobra.NoArgs,
	Short: "List all users",
	Run:   listUsers,
}

// Helpers

func initializeServices() (*services.UserService, *database.DB) {
	// Use injected dependencies for testing
	if testUserService != nil && testDB != nil {
		return testUserService, testDB
	}

	env := envs.NewEnv()
	l, err := logger.New(logger.Config{Level: env.LogLevel})
	if err != nil {
		log.Fatalf("Failed to initialize logger: %v", err)
	}
	db, err := database.New(context.Background(), env.DBPath)
	if err != nil {
		log.Fatalf("Failed to connect to database: %v", err)
	}

	cache := database.NewCacheManager()
	userService := services.NewUserService(db.Users, db.Roles, l, env, cache)

	return userService, db
}

func getSystemAuthInfo() *types.AuthInfo {
	return types.NewCLIAuthInfo()
}

// Command Functions

func createUser(cmd *cobra.Command, args []string) {
	userService, db := initializeServices()
	if testDB == nil {
		defer func() { _ = db.Close(context.Background()) }()
	}

	authInfo := getSystemAuthInfo()

	user, apiErr := userService.CreateUser(context.Background(), authInfo, username, password, displayName, roles)
	if apiErr != nil {
		fatalf("Error creating user: %v", apiErr.Error())
	}
	fmt.Printf("User '%s' created successfully\n", user.Username)
}

func updateUser(cmd *cobra.Command, args []string) {
	userService, db := initializeServices()
	if testDB == nil {
		defer func() { _ = db.Close(context.Background()) }()
	}

	targetUsername := args[0]
	user, err := db.Users.GetByUsername(context.Background(), targetUsername)
	if err != nil {
		fatalf("Failed to find user '%s': %v", targetUsername, err)
	}

	req := &types.UpdateUserRequest{}

	if cmd.Flags().Changed("is-active") {
		active, err := strconv.ParseBool(isActive)
		if err != nil {
			fatalf("Invalid value for is-active flag: %v", err)
		}
		req.IsActive = &active
	}

	if cmd.Flags().Changed("password") {
		req.Password = &password
	}

	if cmd.Flags().Changed("display-name") {
		req.DisplayName = &displayName
	}

	if cmd.Flags().Changed("roles") {
		req.Roles = roles
	}

	authInfo := getSystemAuthInfo()
	updatedUser, apiErr := userService.UpdateUser(context.Background(), authInfo, user.ID, req)
	if apiErr != nil {
		fatalf("Error updating user: %v", apiErr.Error())
	}

	fmt.Printf("User '%s' updated successfully.\n", updatedUser.Username)
}

func listUsers(cmd *cobra.Command, args []string) {
	userService, db := initializeServices()
	if testDB == nil {
		defer func() { _ = db.Close(context.Background()) }()
	}

	users, total, apiErr := userService.ListUsers(context.Background(), page, perPage, username)
	if apiErr != nil {
		fatalf("Error listing users: %v", apiErr.Error())
	}

	fmt.Println("\nUsers:")
	fmt.Println(strings.Repeat("-", 100))
	fmt.Printf("%-36s %-20s %-20s %-10s %-19s\n", "ID", "Username", "Roles", "Active", "Created At")
	fmt.Println(strings.Repeat("-", 100))

	for _, user := range users {
		fmt.Printf("%-36s %-20s %-20s %-10s %-19s\n",
			user.ID,
			user.Username,
			strings.Join(user.Roles, ", "),
			strconv.FormatBool(user.IsActive),
			user.CreatedAt.Format("2006-01-02 15:04:05"),
		)
	}
	fmt.Println(strings.Repeat("-", 100))
	fmt.Printf("\nTotal users: %d\n", total)
}
