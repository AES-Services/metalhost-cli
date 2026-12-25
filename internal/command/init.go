package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	catalogv1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/catalog/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/aes/catalog/v1/catalogv1connect"
	projectv1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/project/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/aes/project/v1/projectv1connect"
	"github.com/AES-Services/metalhost-sdk/metalhost"

	"github.com/AES-Services/metalhost-cli/internal/config"
)

// authResult is what every way of signing in ends with, for the rest of init.
type authResult struct {
	apiKey        string
	principal     string
	organizations []string
	organization  string
	project       string
}

// newInitCommand wires `metalhost init` — the first-run onboarding wizard. Handles four
// auth paths so a brand-new user can go from a fresh laptop to a usable CLI in one command:
//
//  1. Existing API key (legacy / scripted setups)
//  2. Email + password login (existing account, no key)
//  3. Sign up for a new account in the web app, then log in with it
//  4. An account that signs in with Google or GitHub: with an API key from the web app
//
// After auth, the wizard fetches the caller's projects + datacenters, lets the user pick
// defaults, and saves everything to a profile that's set as current.
func newInitCommand(opts *rootOptions) *cobra.Command {
	var nonInteractive, force bool
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Interactive setup — auth, default project, default region",
		Long: `Walks through creating (or updating) a CLI profile end to end.

Handles four authentication paths:
  - Existing API key (paste it)
  - Email + password login
  - Sign up for a new account in the web app, then log in with it
  - Google or GitHub account: make an API key in the web app, and paste it

Saves the credentials, a default project, and a default region as a profile,
and sets the profile as current so subsequent commands need no flags.

Re-run any time to switch endpoints, rotate keys, or change defaults.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runInit(cmd, opts, nonInteractive, force)
		},
	}
	cmd.Flags().BoolVar(&nonInteractive, "non-interactive", false, "fail instead of prompting (for CI)")
	cmd.Flags().BoolVar(&force, "force", false, "overwrite an existing profile without asking")
	return cmd
}

func runInit(cmd *cobra.Command, opts *rootOptions, nonInteractive, force bool) error {
	prompter := newPromptReader(cmd)
	stderr := cmd.ErrOrStderr()
	out := cmd.OutOrStdout()

	// Header
	fmt.Fprintln(stderr)
	fmt.Fprintln(stderr, "  metalhost · first-time setup")
	fmt.Fprintln(stderr, "  ---")
	fmt.Fprintln(stderr, "  This wizard saves a profile to ~/.config/metalhost/config.yaml")
	fmt.Fprintln(stderr, "  so the CLI knows your endpoint, API key, project, and region by")
	fmt.Fprintln(stderr, "  default. Re-run any time to switch endpoints or rotate keys.")
	fmt.Fprintln(stderr)

	cfg, err := config.Load(opts.configPath)
	if err != nil {
		return err
	}

	// 1. Profile name
	defaultName := loginProfile(opts, cfg)
	profileName := defaultWhenEmpty(prompter.readLine(fmt.Sprintf("Profile name [%s]: ", defaultName)), defaultName)
	existing := cfg.Profiles[profileName]
	if existing != nil && !force {
		if nonInteractive {
			return fmt.Errorf("profile %q already exists; pass --force to overwrite", profileName)
		}
		answer := strings.ToLower(strings.TrimSpace(prompter.readLine(
			fmt.Sprintf("Profile %q already exists. Overwrite? [y/N]: ", profileName))))
		if answer != "y" && answer != "yes" {
			return &exitError{code: exitGeneric, message: "aborted; nothing was changed. To keep this profile, run `metalhost init --profile NAME` with a new name"}
		}
	}

	// 2. Endpoint
	defaultEndpoint := profileEndpoint(opts, existing)
	endpoint := strings.TrimRight(defaultWhenEmpty(prompter.readLine(fmt.Sprintf("API endpoint [%s]: ", defaultEndpoint)), defaultEndpoint), "/")
	if err := checkEndpoint(endpoint); err != nil {
		return err
	}

	// 3. Auth method
	fmt.Fprintln(stderr)
	fmt.Fprintln(stderr, "How would you like to authenticate?")
	fmt.Fprintln(stderr, "  [1] I have an API key (paste it)")
	fmt.Fprintln(stderr, "  [2] Log in with email + password (existing account)")
	fmt.Fprintln(stderr, "  [3] Sign up for a new account (opens the web app)")
	fmt.Fprintln(stderr, "  [4] I sign in with Google or GitHub")
	fmt.Fprintln(stderr)

	if nonInteractive {
		return errors.New("--non-interactive requires METALHOST_API_KEY + METALHOST_ENDPOINT; use `metalhost auth login --api-key` for scripted setup")
	}

	method := strings.TrimSpace(prompter.readLine("Pick [1-4]: "))
	if method == "" {
		method = "1"
	}

	ctx := cmd.Context()
	var result *authResult
	switch method {
	case "1":
		result, err = authViaAPIKey(ctx, prompter, endpoint, opts.userAgentString())
	case "2":
		result, err = authViaLogin(ctx, prompter, endpoint, opts.userAgentString())
	case "3":
		result, err = authViaSignup(ctx, prompter, stderr, endpoint, opts.userAgentString())
	case "4":
		fmt.Fprintf(stderr, "\n%s\n", makeAPIKey(endpoint))
		result, err = authViaAPIKey(ctx, prompter, endpoint, opts.userAgentString())
	default:
		return fmt.Errorf("unknown choice %q (expected 1-4)", method)
	}
	if err != nil {
		return err
	}

	// 4. Build an authenticated SDK config for the picker calls.
	sdkCfg := apiConfig(endpoint, result.apiKey, opts.userAgentString())

	// 5. Project selection. A new account has an organization but no project yet: it makes its first
	// one here, as it would on the web app's welcome page.
	if result.project == "" && len(result.organizations) > 0 {
		result.organization = result.organizations[pickOne(prompter, "organization", result.organizations)]
		result.project, err = pickOrCreateProject(ctx, prompter, sdkCfg, result.organization)
		if err != nil {
			return err
		}
	} else if result.project != "" {
		fmt.Fprintf(stderr, "\nUsing project %s\n", result.project)
	}

	// 6. Region selection.
	region := pickDatacenter(ctx, prompter, sdkCfg)

	// 7. Save profile.
	saved := &config.Profile{
		Endpoint:     endpoint,
		APIKey:       result.apiKey,
		Organization: result.organization,
		Project:      result.project,
		Region:       region,
	}
	if existing != nil {
		saved.Format = existing.Format
	}
	cfg.Profiles[profileName] = saved
	cfg.CurrentProfile = profileName
	if err := config.Save(opts.configPath, cfg); err != nil {
		return fmt.Errorf("save config: %w", err)
	}

	// 8. Confirmation + next steps
	fmt.Fprintln(out)
	fmt.Fprintf(out, "✓ Saved profile %q and set it as current.\n", profileName)
	if result.principal != "" {
		fmt.Fprintf(out, "  Authenticated as %s.\n", result.principal)
	}
	fmt.Fprintln(out)
	fmt.Fprintln(out, "Next:")
	if result.organization == "" {
		fmt.Fprintln(out, "  metalhost org create NAME       # you are in no organization yet; run init again after it")
		return nil
	}
	fmt.Fprintln(out, "  metalhost auth whoami           # confirm the saved identity")
	fmt.Fprintln(out, "  metalhost catalog datacenter list")
	fmt.Fprintln(out, "  metalhost vm list")
	return nil
}

// ─────────────────────── Auth branches ───────────────────────

func authViaAPIKey(ctx context.Context, p *promptReader, endpoint, userAgent string) (*authResult, error) {
	apiKey, err := p.readPassword("API key (input hidden): ")
	if err != nil {
		return nil, fmt.Errorf("read api key: %w", err)
	}
	apiKey = strings.TrimSpace(apiKey)
	if apiKey == "" {
		return nil, errors.New("API key is required")
	}
	return identify(ctx, endpoint, apiKey, userAgent)
}

func authViaLogin(ctx context.Context, p *promptReader, endpoint, userAgent string) (*authResult, error) {
	_, apiKey, err := signInWithPassword(p, iamClientForEndpoint(endpoint, userAgent), "")
	if err != nil {
		return nil, err
	}
	return identify(ctx, endpoint, apiKey, userAgent)
}

// identify checks an API key and finds out what it can be used for.
func identify(ctx context.Context, endpoint, apiKey, userAgent string) (*authResult, error) {
	id, err := callerIdentity(ctx, endpoint, apiKey, userAgent)
	if err != nil {
		return nil, fmt.Errorf("check the API key: %w", err)
	}
	r := &authResult{apiKey: apiKey, principal: id.GetPrincipal(), organizations: id.GetAccessibleOrganizations(), project: id.GetScopeProject()}
	if r.project == "" {
		r.project = id.GetDefaultProject()
	}
	if r.organization = organizationIn(r.project); r.organization == "" && len(r.organizations) > 0 {
		r.organization = r.organizations[0]
	}
	return r, nil
}

// authViaSignup sends the user to the web app for the account itself, then logs in with it.
func authViaSignup(ctx context.Context, p *promptReader, stderr io.Writer, endpoint, userAgent string) (*authResult, error) {
	fmt.Fprintln(stderr)
	if err := openSignupPage(stderr, endpoint); err != nil {
		return nil, err
	}
	fmt.Fprintln(stderr, "If you sign up with Google or GitHub, stop here with Ctrl-C, run `metalhost init` again and pick 4.")
	fmt.Fprintln(stderr)
	p.readLine("When you have confirmed your email address, press Enter to log in: ")
	return authViaLogin(ctx, p, endpoint, userAgent)
}

// ─────────────────────── Pickers ───────────────────────

// pickOrCreateProject lets the person pick one of the organization's projects, or make the first one.
func pickOrCreateProject(ctx context.Context, p *promptReader, sdkCfg metalhost.Config, orgName string) (string, error) {
	pc := projectv1connect.NewProjectServiceClient(sdkCfg.Client(), sdkCfg.BaseURL())
	listResp, err := pc.ListProjects(ctx, connect.NewRequest(&projectv1.ListProjectsRequest{Parent: orgName, PageSize: 100}))
	if err != nil {
		return "", fmt.Errorf("list projects: %w", err)
	}
	if projects := listResp.Msg.GetProjects(); len(projects) > 0 {
		names := make([]string, len(projects))
		for i, pr := range projects {
			names[i] = describeName(pr.GetName(), pr.GetDisplayName())
		}
		return projects[pickOne(p, "project", names)].GetName(), nil
	}

	stderr := p.w.ErrOrStderr()
	fmt.Fprintf(stderr, "\nThere are no projects under %s yet.\n", orgName)
	slug := defaultWhenEmpty(p.readLine("Slug for your first project (used in resource names) [default]: "), "default")
	displayName := defaultWhenEmpty(p.readLine(fmt.Sprintf("Display name [%s]: ", slug)), slug)
	createResp, err := pc.CreateProject(ctx, connect.NewRequest(&projectv1.CreateProjectRequest{
		Name:        "projects/" + slug,
		DisplayName: displayName,
		Parent:      orgName,
	}))
	if err != nil {
		// The sign-in worked, and is worth saving without a project.
		fmt.Fprintf(stderr, "  → it was not created: %s\n    Saving without a default project. Make one with `metalhost project create NAME --org %s`.\n", errorText(err), orgName)
		return "", nil
	}
	fmt.Fprintf(stderr, "  → created %s\n", createResp.Msg.GetProject().GetName())
	return createResp.Msg.GetProject().GetName(), nil
}

func pickDatacenter(ctx context.Context, p *promptReader, sdkCfg metalhost.Config) string {
	cc := catalogv1connect.NewCatalogServiceClient(sdkCfg.Client(), sdkCfg.BaseURL())
	resp, err := cc.ListDatacenters(ctx, connect.NewRequest(&catalogv1.ListDatacentersRequest{PageSize: 100}))
	if err != nil {
		fmt.Fprintf(p.w.ErrOrStderr(), "  → could not list the datacenters: %s\n    Saving without a default region.\n", errorText(err))
		return ""
	}
	dcs := resp.Msg.GetDatacenters()
	if len(dcs) == 0 {
		fmt.Fprintln(p.w.ErrOrStderr(), "  → no datacenters visible; saving without a default region")
		return ""
	}
	names := make([]string, len(dcs))
	for i, d := range dcs {
		names[i] = describeName(d.GetName(), d.GetDisplayName())
	}
	return dcs[pickOne(p, "datacenter", names)].GetName()
}

// pickOne asks which of the choices is the default from now on, and returns its index. The only one
// there is needs no question.
func pickOne(p *promptReader, what string, choices []string) int {
	stderr := p.w.ErrOrStderr()
	if len(choices) == 1 {
		fmt.Fprintf(stderr, "\nUsing %s %s (only option)\n", what, choices[0])
		return 0
	}
	fmt.Fprintf(stderr, "\nAvailable %ss:\n", what)
	for i, choice := range choices {
		fmt.Fprintf(stderr, "    [%d] %s\n", i+1, choice)
	}
	for {
		n, err := strconv.Atoi(defaultWhenEmpty(p.readLine(fmt.Sprintf("Pick a default %s [1]: ", what)), "1"))
		if err == nil && n >= 1 && n <= len(choices) {
			return n - 1
		}
		fmt.Fprintf(stderr, "  → invalid choice; enter 1-%d\n", len(choices))
	}
}

func describeName(name, displayName string) string {
	if displayName == "" {
		return name
	}
	return name + " — " + displayName
}

// ─────────────────────── Helpers ───────────────────────

func defaultWhenEmpty(value, fallback string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return fallback
	}
	return value
}
