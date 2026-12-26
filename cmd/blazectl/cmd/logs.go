package cmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/good-yellow-bee/blazelog/internal/api/projects"
	"github.com/spf13/cobra"
)

var (
	logsProjectName string
	logsProjectID   string
	logsSearchText  string
	logsForce       bool
)

var logsCmd = &cobra.Command{
	Use:   "logs",
	Short: "Manage stored logs (admin)",
	Long: `Admin commands for stored logs. They work through the API of the running server.

Examples:
  # Preview and erase entries containing a text within a project
  blazelog logs erase --project my-shop --text "user@example.com" --server https://logs.example.com --admin-user admin`,
}

var logsEraseCmd = &cobra.Command{
	Use:   "erase",
	Short: "Delete the entries of a project that contain a text",
	Long: `Find and delete the log entries of a project that contain a text.

First shows how many entries match and asks for confirmation. The running server
deletes them and corrects its summary tables.

Examples:
  blazelog logs erase --project my-shop --text "user@example.com" --server https://logs.example.com --admin-user admin
  blazelog logs erase --project-id <uuid> --text "order-123" --server https://logs.example.com --admin-user admin --force`,
	RunE: func(cmd *cobra.Command, args []string) error {
		text := strings.TrimSpace(logsSearchText)
		if text == "" {
			return errors.New("--text is required")
		}
		if logsProjectName == "" && logsProjectID == "" {
			return errors.New("specify --project or --project-id")
		}

		ctx := context.Background()
		client, err := loginFromFlags(ctx)
		if err != nil {
			return err
		}
		defer client.logout(ctx)

		project, err := client.project(ctx, logsProjectName, logsProjectID)
		// Logs outlive a project deleted with --skip-logs; the server knows them by the id.
		recordMissing := errors.Is(err, errProjectNotFound) && logsProjectID != ""
		if recordMissing {
			fmt.Printf("There is no record of a project with ID %s: searching the entries still kept under it.\n", logsProjectID)
			project, err = &projects.ProjectResponse{ID: logsProjectID, Name: logsProjectID}, nil
		}
		if err != nil {
			return err
		}
		preview, err := client.eraseLogs(ctx, project.ID, text, false)
		var answer *apiError
		if recordMissing && errors.As(err, &answer) && answer.code == "NOT_FOUND" {
			return fmt.Errorf("%w: no log entries are kept under ID %s either: check the ID (after an earlier erasure this means that none are left)", errProjectNotFound, logsProjectID)
		}
		if err != nil {
			return fmt.Errorf("count matching logs: %w", err)
		}

		if text != logsSearchText {
			// Without the text: it may be personal data, and with --force the output is often kept.
			fmt.Println("Warning: spaces at the ends of --text are ignored.")
		}
		fmt.Printf("Found %d matching log entries in project '%s'.\n", preview.Matching, project.Name)
		if preview.Matching == 0 {
			return nil
		}
		prompt := fmt.Sprintf("Delete %d matching log entries containing %q from project '%s'? [y/N]: ", preview.Matching, text, project.Name)
		if ok, err := confirmed(logsForce, prompt); !ok {
			return err
		}

		result, err := client.eraseLogs(ctx, project.ID, text, true)
		if err != nil {
			return fmt.Errorf("erase logs: %w", err)
		}
		fmt.Printf("Deleted %d matching log entries from project '%s'.\n", result.Deleted, project.Name)
		return nil
	},
}

func init() {
	rootCmd.AddCommand(logsCmd)
	logsCmd.AddCommand(logsEraseCmd)

	logsEraseCmd.Flags().StringVar(&logsProjectName, "project", "", "project name")
	logsEraseCmd.Flags().StringVar(&logsProjectID, "project-id", "", "project ID")
	logsEraseCmd.Flags().StringVar(&logsSearchText, "text", "", "text to search and erase (required)")
	logsEraseCmd.Flags().BoolVar(&logsForce, "force", false, "skip confirmation prompt")
	addAPIFlags(logsEraseCmd)
	_ = logsEraseCmd.MarkFlagRequired("text")
}

// confirmed asks for a yes unless force is set. No answer at all is an error, so that a script notices.
func confirmed(force bool, prompt string) (bool, error) {
	if force {
		return true, nil
	}
	fmt.Print(prompt)
	return answeredYes(os.Stdin)
}

func answeredYes(in io.Reader) (bool, error) {
	line, err := bufio.NewReader(in).ReadString('\n')
	// The end of the input ends an answer too; any other error leaves it unfinished.
	if err != nil && (line == "" || !errors.Is(err, io.EOF)) {
		return false, fmt.Errorf("no answer, nothing was deleted (--force skips the question): %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(line), "y") {
		fmt.Println("Canceled.")
		return false, nil
	}
	return true, nil
}
