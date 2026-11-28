package cli

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
)

var rootCmd = &cobra.Command{
	Use:   "lili-agent",
	Short: "Lili Agent service and boilerplate",
	Long:  `Lili Agent backend framework and service`,
	Run: func(cmd *cobra.Command, args []string) {
		fmt.Println("Lili Agent")
		fmt.Println("Use one of the following commands: 'serve', 'migrate' or 'user'.")
	},
}

func Execute() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
}

func init() {
	rootCmd.AddCommand(serveCmd)
	rootCmd.AddCommand(migrateCmd)
	rootCmd.AddCommand(userCmd)
}
