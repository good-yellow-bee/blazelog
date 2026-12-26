package cmd

import (
	"bufio"
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/good-yellow-bee/blazelog/internal/models"
	"github.com/good-yellow-bee/blazelog/internal/storage"
)

var (
	agentName     string
	agentID       string
	agentProjects []string
	agentForce    bool
)

var agentCmd = &cobra.Command{
	Use:   "agent",
	Short: "Agent management commands",
	Long: `Commands for the agents that may send logs to this server.

Every agent has a key and one or more projects. It can store entries only in
these projects. Changes work at once, also for connected agents.
These commands operate directly on the database file.

Examples:
  umask 077  # nobody else can read the key files
  blazelog agent create --name shop1 --project my-shop > shop1.key
  blazelog agent list
  blazelog agent set-projects --name shop1 --project my-shop --project my-other-shop
  blazelog agent renew-key --name shop1 > shop1.key
  blazelog agent remove --name shop1`,
}

var agentListCmd = &cobra.Command{
	Use:   "list",
	Short: "List all agents and their projects",
	Args:  cobra.NoArgs,
	RunE: withAgents(func(cmd *cobra.Command, store *storage.SQLiteStorage) error {
		agents, err := store.Agents().List(cmd.Context())
		if err != nil {
			return err
		}
		projects, err := store.Projects().List(cmd.Context())
		if err != nil {
			return err
		}
		names := make(map[string]string, len(projects))
		for _, p := range projects {
			names[p.ID] = p.Name
		}
		out := cmd.OutOrStdout()
		for _, a := range agents {
			fmt.Fprintf(out, "%s  %s  (created %s)\n", a.ID, a.Name, a.CreatedAt.Format("2006-01-02 15:04"))
			for _, id := range a.ProjectIDs {
				fmt.Fprintf(out, "    project %s  %s\n", id, names[id])
			}
		}
		fmt.Fprintf(out, "Total: %d agent(s)\n", len(agents))
		return nil
	}),
}

var agentCreateCmd = &cobra.Command{
	Use:   "create",
	Short: "Create an agent and print its key",
	Long: `Create an agent and print its key. The key is shown only once.

The key goes to standard output, everything else to standard error, so it can be
redirected to the file that agent.key_file names.

For an agent that already sends logs, give its ID with --id, so its new entries
carry the same agent ID as the old ones.

Example:
  blazelog agent create --name shop1 --project my-shop > shop1.key`,
	Args: cobra.NoArgs,
	RunE: withAgents(func(cmd *cobra.Command, store *storage.SQLiteStorage) error {
		projectIDs, err := projectIDsOf(cmd.Context(), store.Projects(), agentProjects)
		if err != nil {
			return err
		}
		agent, key, err := models.NewAgent(agentID, agentName, projectIDs)
		if err != nil {
			return err
		}
		if err := store.Agents().Create(cmd.Context(), agent); err != nil {
			return err
		}
		info := cmd.ErrOrStderr()
		fmt.Fprintf(info, "Agent created: %s (%s)\n", agent.Name, agent.ID)
		for i, id := range projectIDs {
			fmt.Fprintf(info, "  project_id of %s: %s\n", agentProjects[i], id)
		}
		fmt.Fprintln(info, "Its key, shown only now:")
		return printKey(cmd, key)
	}),
}

var agentSetProjectsCmd = &cobra.Command{
	Use:   "set-projects",
	Short: "Replace the projects of an agent",
	Args:  cobra.NoArgs,
	RunE: withAgents(func(cmd *cobra.Command, store *storage.SQLiteStorage) error {
		if len(agentProjects) == 0 {
			return fmt.Errorf("--project is required at least once")
		}
		agent, err := resolveAgent(cmd.Context(), store.Agents())
		if err != nil {
			return err
		}
		projectIDs, err := projectIDsOf(cmd.Context(), store.Projects(), agentProjects)
		if err != nil {
			return err
		}
		if err := store.Agents().SetProjects(cmd.Context(), agent.ID, projectIDs); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Projects of agent %s: %s\n", agent.Name, strings.Join(projectIDs, ", "))
		return nil
	}),
}

var agentRenewKeyCmd = &cobra.Command{
	Use:   "renew-key",
	Short: "Give an agent a new key and print it; the old key no longer works",
	Args:  cobra.NoArgs,
	RunE: withAgents(func(cmd *cobra.Command, store *storage.SQLiteStorage) error {
		agent, err := resolveAgent(cmd.Context(), store.Agents())
		if err != nil {
			return err
		}
		key := models.NewAgentKey()
		if err := store.Agents().SetKeyHash(cmd.Context(), agent.ID, models.HashAgentKey(key)); err != nil {
			return err
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "New key of agent %s, shown only now:\n", agent.Name)
		return printKey(cmd, key)
	}),
}

var agentRemoveCmd = &cobra.Command{
	Use:   "remove",
	Short: "Remove an agent; the entries it stored stay",
	Args:  cobra.NoArgs,
	RunE: withAgents(func(cmd *cobra.Command, store *storage.SQLiteStorage) error {
		agent, err := resolveAgent(cmd.Context(), store.Agents())
		if err != nil {
			return err
		}
		if !agentForce {
			fmt.Fprintf(cmd.OutOrStdout(), "Remove agent '%s'? [y/N]: ", agent.Name)
			confirm, _ := bufio.NewReader(cmd.InOrStdin()).ReadString('\n') // no answer means no
			if !strings.EqualFold(strings.TrimSpace(confirm), "y") {
				fmt.Fprintln(cmd.OutOrStdout(), "Canceled.")
				return nil
			}
		}
		if err := store.Agents().Delete(cmd.Context(), agent.ID); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Agent removed: %s\n", agent.Name)
		return nil
	}),
}

func init() {
	rootCmd.AddCommand(agentCmd)
	agentCmd.PersistentFlags().StringVar(&projectDBPath, "db", defaultDBPath, "path to SQLite database file")
	for _, c := range []*cobra.Command{agentCreateCmd, agentSetProjectsCmd, agentRenewKeyCmd, agentRemoveCmd} {
		c.Flags().StringVar(&agentName, "name", "", "agent name")
		c.Flags().StringVar(&agentID, "id", "", "agent ID")
	}
	for _, c := range []*cobra.Command{agentCreateCmd, agentSetProjectsCmd} {
		c.Flags().StringArrayVar(&agentProjects, "project", nil, "project name or ID, repeat for more")
	}
	agentRemoveCmd.Flags().BoolVar(&agentForce, "force", false, "skip confirmation prompt")
	agentCmd.AddCommand(agentListCmd, agentCreateCmd, agentSetProjectsCmd, agentRenewKeyCmd, agentRemoveCmd)
}

// printKey writes a key that is stored already and cannot be shown again.
func printKey(cmd *cobra.Command, key string) error {
	if _, err := fmt.Fprintln(cmd.OutOrStdout(), key); err != nil {
		return fmt.Errorf("the agent is saved, but its key was not written: get a new one with 'agent renew-key': %w", err)
	}
	return nil
}

// withAgents runs an agent command with the database open.
func withAgents(run func(*cobra.Command, *storage.SQLiteStorage) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, _ []string) error {
		store, err := openProjectDB()
		if err != nil {
			return err
		}
		defer store.Close()
		return run(cmd, store)
	}
}

// resolveAgent finds the agent that --id or --name means.
func resolveAgent(ctx context.Context, repo storage.AgentRepository) (*models.Agent, error) {
	var agent *models.Agent
	var err error
	switch {
	case agentID != "" && agentName != "":
		return nil, fmt.Errorf("specify --name or --id, not both")
	case agentID != "":
		agent, err = repo.GetByID(ctx, agentID)
	case agentName != "":
		agent, err = repo.GetByName(ctx, agentName)
	default:
		return nil, fmt.Errorf("specify --name or --id")
	}
	if err != nil {
		return nil, err
	}
	if agent == nil {
		return nil, storage.ErrAgentNotFound
	}
	return agent, nil
}

// projectIDsOf returns the IDs of projects given by name or ID.
func projectIDsOf(ctx context.Context, repo storage.ProjectRepository, projects []string) ([]string, error) {
	ids := make([]string, len(projects))
	for i, p := range projects {
		project, err := repo.GetByID(ctx, p)
		if err == nil && project == nil {
			project, err = resolveProject(ctx, repo, p, "")
		}
		if err != nil {
			return nil, err
		}
		ids[i] = project.ID
	}
	return ids, nil
}
