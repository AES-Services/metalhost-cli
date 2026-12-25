package command

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/AES-Services/metalhost-cli/internal/config"
	iamv1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/iam/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/aes/iam/v1/iamv1connect"
	"github.com/AES-Services/metalhost-sdk/metalhost"
)

// loopbackTimeout caps how long the CLI waits for the browser-side OIDC redirect to land back
// on the loopback listener. Long enough that a slow user can finish the flow, short enough
// that a stale process doesn't hang forever.
const loopbackTimeout = 5 * time.Minute

// authFlowsCommands attaches the signup / verify / login(email,oidc) / link subcommands to an
// existing `auth` command. Called from newAuthCommand to keep root.go small.
func authFlowsCommands(auth *cobra.Command, opts *rootOptions) {
	auth.AddCommand(newGitHubWorkloadCommand(opts))
	auth.AddCommand(newSignupCommand(opts))
	auth.AddCommand(newVerifyEmailCommand(opts))
	auth.AddCommand(newLinkOidcCommand(opts))
	auth.AddCommand(newMFASubmitCommand(opts))
}

// newMFASubmitCommand exposes SubmitMFAChallenge for scripted / non-interactive callers.
// Logging in here asks for the code itself; this subcommand is for a script that has the challenge
// token of a login it made on its own.
func newMFASubmitCommand(opts *rootOptions) *cobra.Command {
	var challenge, totp, recovery string
	cmd := &cobra.Command{
		Use:   "mfa-submit",
		Short: "Finish a login that asked for a second factor, with a 6-digit code or a recovery code",
		RunE: func(cmd *cobra.Command, _ []string) error {
			endpoint, err := loginEndpoint(opts)
			if err != nil {
				return err
			}
			if strings.TrimSpace(challenge) == "" {
				return errors.New("--challenge is required")
			}
			client := iamClientForEndpoint(endpoint, opts.userAgentString())
			if strings.TrimSpace(totp) == "" && strings.TrimSpace(recovery) == "" {
				principal, secret, err := completeMFAChallenge(newPromptReader(cmd), client, challenge)
				if err != nil {
					return err
				}
				return saveLoginResult(cmd, opts, endpoint, principal, secret, "", "")
			}
			resp, err := client.SubmitMFAChallenge(cmd.Context(), connect.NewRequest(&iamv1.SubmitMFAChallengeRequest{
				ChallengeToken: challenge,
				TotpCode:       strings.TrimSpace(totp),
				RecoveryCode:   strings.TrimSpace(recovery),
			}))
			if err != nil {
				return err
			}
			return saveLoginResult(cmd, opts, endpoint, resp.Msg.GetPrincipal(), resp.Msg.GetSecret(), "", "")
		},
	}
	cmd.Flags().StringVar(&challenge, "challenge", "", "challenge token returned by a prior Login")
	cmd.Flags().StringVar(&totp, "totp", "", "6-digit code from the authenticator app (you are asked when you leave it out)")
	cmd.Flags().StringVar(&recovery, "recovery", "", "recovery code, which works once (stays in your shell history: leave it out to be asked)")
	return cmd
}

// newSignupCommand opens the web app's sign-up page. Accounts are created only there: signing up
// takes accepting the terms and a check that a person is doing it, which a terminal cannot do.
func newSignupCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "signup",
		Short: "Open the web page where you create a Metalhost account",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			endpoint, err := loginEndpoint(opts)
			if err != nil {
				return err
			}
			if err := openSignupPage(cmd.OutOrStdout(), endpoint); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Once you have an account, run `metalhost init` to log in here.")
			return nil
		},
	}
	// Typed on the page now. An old command line that has them still opens it.
	for _, name := range []string{"email", "display-name"} {
		cmd.Flags().String(name, "", "")
		_ = cmd.Flags().MarkDeprecated(name, "you enter it on the sign-up page")
	}
	return cmd
}

// loginProfile is the profile a sign-in is saved to. It may not exist yet: signing in makes it.
func loginProfile(opts *rootOptions, cfg *config.File) string {
	for _, name := range []string{opts.profile, os.Getenv("METALHOST_PROFILE"), cfg.CurrentProfile} {
		if name = strings.TrimSpace(name); name != "" {
			return name
		}
	}
	return "default"
}

// loginEndpoint is the API that a sign-in goes to: the one asked for, or else the one of the profile
// it is saved to, or else production.
func loginEndpoint(opts *rootOptions) (string, error) {
	cfg, err := config.Load(opts.configPath)
	if err != nil {
		return "", err
	}
	endpoint := profileEndpoint(opts, cfg.Profiles[loginProfile(opts, cfg)])
	return endpoint, checkEndpoint(endpoint)
}

func profileEndpoint(opts *rootOptions, prof *config.Profile) string {
	saved := ""
	if prof != nil {
		saved = prof.Endpoint
	}
	for _, endpoint := range []string{opts.endpoint, os.Getenv("METALHOST_ENDPOINT"), saved} {
		if endpoint = strings.TrimRight(strings.TrimSpace(endpoint), "/"); endpoint != "" {
			return endpoint
		}
	}
	return productionEndpoint
}

// openSignupPage prints the sign-up page's address and tries to open it. The address is always
// printed: over SSH there is no browser to open.
func openSignupPage(w io.Writer, endpoint string) error {
	app, err := webApp(endpoint)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "Create your account in a browser:\n  %s/signup\n", app)
	_ = openBrowser(app + "/signup")
	return nil
}

// newVerifyEmailCommand consumes the token of a verification email and saves the resulting API key
// to the active profile (or the default if none is selected).
func newVerifyEmailCommand(opts *rootOptions) *cobra.Command {
	var token string
	cmd := &cobra.Command{
		Use:   "verify",
		Short: "Complete email verification using the token from the signup email.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			endpoint, err := loginEndpoint(opts)
			if err != nil {
				return err
			}
			if strings.TrimSpace(token) == "" {
				return errors.New("--token is required")
			}
			client := iamClientForEndpoint(endpoint, opts.userAgentString())
			resp, err := client.VerifyEmail(cmd.Context(), connect.NewRequest(&iamv1.VerifyEmailRequest{Token: token}))
			if err != nil {
				return err
			}
			return saveLoginResult(cmd, opts, endpoint, resp.Msg.GetPrincipal(),
				resp.Msg.GetSecret(), resp.Msg.GetOrganizationName(), resp.Msg.GetProjectName())
		},
	}
	cmd.Flags().StringVar(&token, "token", "", "verification token from the signup email")
	return cmd
}

// passwordLogin runs the email/password Login flow and saves the resulting API key. Surfaced
// from newAuthCommand's existing login subcommand via the --email flag.
func passwordLogin(cmd *cobra.Command, opts *rootOptions, email string) error {
	endpoint, err := loginEndpoint(opts)
	if err != nil {
		return err
	}
	client := iamClientForEndpoint(endpoint, opts.userAgentString())
	principal, secret, err := signInWithPassword(newPromptReader(cmd), client, email)
	if err != nil {
		return err
	}
	return saveLoginResult(cmd, opts, endpoint, principal, secret, "", "")
}

// signInWithPassword signs in with an email address and a password, and with a code when the
// account has a second factor: the first answer is then only a challenge.
func signInWithPassword(pr *promptReader, client iamv1connect.IamServiceClient, email string) (principal, secret string, err error) {
	email = strings.TrimSpace(strings.ToLower(pr.promptIfEmpty(email, "Email: ")))
	if email == "" {
		return "", "", errors.New("email is required")
	}
	password, err := pr.readPassword("Password (input hidden): ")
	if err != nil {
		return "", "", fmt.Errorf("read password: %w", err)
	}
	if password == "" {
		return "", "", errors.New("password is required")
	}
	resp, err := client.Login(pr.w.Context(), connect.NewRequest(&iamv1.LoginRequest{Email: email, Password: password}))
	if err != nil {
		return "", "", err
	}
	if challenge := strings.TrimSpace(resp.Msg.GetMfaChallengeToken()); challenge != "" {
		return completeMFAChallenge(pr, client, challenge)
	}
	return resp.Msg.GetPrincipal(), resp.Msg.GetSecret(), nil
}

// completeMFAChallenge asks for a code of the authenticator app or a recovery code, and finishes the
// sign-in with it.
func completeMFAChallenge(pr *promptReader, client iamv1connect.IamServiceClient, challenge string) (principal, secret string, err error) {
	stderr := pr.w.ErrOrStderr()
	fmt.Fprintln(stderr, "Multi-factor authentication required.")
	code := strings.TrimSpace(pr.readLine("6-digit code (or 'recovery' to use a recovery code): "))
	req := &iamv1.SubmitMFAChallengeRequest{ChallengeToken: challenge}
	if strings.EqualFold(code, "recovery") {
		rc, err := pr.readPassword("Recovery code: ")
		if err != nil {
			return "", "", err
		}
		req.RecoveryCode = strings.TrimSpace(rc)
	} else {
		req.TotpCode = code
	}
	if req.GetTotpCode() == "" && req.GetRecoveryCode() == "" {
		return "", "", refuse("a code is required to sign in to this account")
	}
	resp, err := client.SubmitMFAChallenge(pr.w.Context(), connect.NewRequest(req))
	if err != nil {
		return "", "", err
	}
	if resp.Msg.GetUsedRecoveryCode() {
		fmt.Fprintln(stderr, "Note: recovery code consumed — re-enroll a fresh authenticator device when convenient.")
	}
	return resp.Msg.GetPrincipal(), resp.Msg.GetSecret(), nil
}

// oidcLogin runs the OIDC loopback browser flow against the named provider and saves the API
// key. The provider must already be registered server-side (admin OIDC RPCs); standard slugs
// are "google" and "github" but operators can register others.
func oidcLogin(cmd *cobra.Command, opts *rootOptions, providerSlug string) error {
	endpoint, err := loginEndpoint(opts)
	if err != nil {
		return err
	}
	providerName := "oidc-providers/" + strings.TrimSpace(providerSlug)
	client := iamClientForEndpoint(endpoint, opts.userAgentString())

	loopback, err := startLoopbackListener(cmd.Context())
	if err != nil {
		return err
	}
	defer loopback.shutdown()

	begin, err := client.StartOidcLogin(cmd.Context(), connect.NewRequest(&iamv1.StartOidcLoginRequest{
		ProviderName: providerName, RedirectUri: loopback.redirectURI,
	}))
	if browserSignInRefused(err) {
		return &exitError{code: exitInvalid, cause: err, message: "signing in with a browser is not available from the CLI yet.\n" +
			makeAPIKey(endpoint) + "\nThen set METALHOST_API_KEY to it and run `metalhost auth login --api-key`, or run `metalhost init` and paste it."}
	}
	if err != nil {
		return err
	}
	openAuthorizePage(cmd, begin.Msg.GetAuthorizeUrl())

	code, state, err := loopback.wait(cmd.Context())
	if err != nil {
		return err
	}
	if state != begin.Msg.GetState() {
		return errors.New("state mismatch — possible CSRF; aborting")
	}
	complete, err := client.CompleteOidcLogin(cmd.Context(), connect.NewRequest(&iamv1.CompleteOidcLoginRequest{
		ProviderName: providerName, Code: code, State: state, RedirectUri: loopback.redirectURI,
	}))
	if err != nil {
		return err
	}
	if challenge := strings.TrimSpace(complete.Msg.GetMfaChallengeToken()); challenge != "" {
		principal, secret, err := completeMFAChallenge(newPromptReader(cmd), client, challenge)
		if err != nil {
			return err
		}
		return saveLoginResult(cmd, opts, endpoint, principal, secret, "", "")
	}
	return saveLoginResult(cmd, opts, endpoint, complete.Msg.GetPrincipal(), complete.Msg.GetSecret(), "", "")
}

// browserSignInRefused reports whether the API does not send a browser back to the address on this
// machine that the CLI waits at.
func browserSignInRefused(err error) bool {
	return connect.CodeOf(err) == connect.CodeFailedPrecondition && strings.Contains(err.Error(), "redirect_uri")
}

// makeAPIKey says where in the web app an API key is made. That is how someone signs in here who has
// no password, only a Google or GitHub account.
func makeAPIKey(endpoint string) string {
	where := "the web app"
	if app, err := webApp(endpoint); err == nil {
		where = app
	}
	return fmt.Sprintf("Make an API key instead: open your project in %s and go to Developers > Personal API keys.", where)
}

// openAuthorizePage opens the provider's page, and always prints its address: over SSH the browser
// that opens, if any, is not in front of the person.
func openAuthorizePage(cmd *cobra.Command, target string) {
	fmt.Fprintf(cmd.OutOrStdout(), "Continue in your browser. If it does not open, go to:\n  %s\n", target)
	_ = openBrowser(target)
}

// newLinkOidcCommand attaches an OIDC identity to the already-authenticated user. Usage:
// `metalhost auth link --oidc google` opens the browser to Google, the resulting (provider, subject)
// is recorded against the caller's principal so subsequent OIDC logins resolve to the same
// account.
func newLinkOidcCommand(opts *rootOptions) *cobra.Command {
	var providerSlug string
	cmd := &cobra.Command{
		Use:   "link",
		Short: "Link an OIDC identity (google|github) to the authenticated user.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, err := loadCommandContext(opts)
			if err != nil {
				return err
			}
			if strings.TrimSpace(ctx.profile.APIKey) == "" {
				return errors.New("must be logged in (set METALHOST_API_KEY or run `metalhost auth login`)")
			}
			providerSlug = strings.TrimSpace(providerSlug)
			if providerSlug == "" {
				return errors.New("--oidc google|github is required")
			}
			providerName := "oidc-providers/" + providerSlug
			client, err := ctx.iamClient()
			if err != nil {
				return err
			}
			loopback, err := startLoopbackListener(cmd.Context())
			if err != nil {
				return err
			}
			defer loopback.shutdown()

			begin, err := client.LinkOidcProvider(cmd.Context(), connect.NewRequest(&iamv1.LinkOidcProviderRequest{
				ProviderName: providerName, RedirectUri: loopback.redirectURI,
			}))
			if browserSignInRefused(err) {
				return &exitError{code: exitInvalid, cause: err, message: "linking a Google or GitHub account is not available from the CLI yet. Nothing was changed; you sign in as before."}
			}
			if err != nil {
				return err
			}
			openAuthorizePage(cmd, begin.Msg.GetAuthorizeUrl())

			code, state, err := loopback.wait(cmd.Context())
			if err != nil {
				return err
			}
			if state != begin.Msg.GetState() {
				return errors.New("state mismatch — possible CSRF; aborting")
			}
			if _, err := client.CompleteOidcLogin(cmd.Context(), connect.NewRequest(&iamv1.CompleteOidcLoginRequest{
				ProviderName: providerName, Code: code, State: state, RedirectUri: loopback.redirectURI,
			})); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Linked %s to %s.\n", providerName, ctx.profile.Endpoint)
			return nil
		},
	}
	cmd.Flags().StringVar(&providerSlug, "oidc", "", "provider slug (google|github)")
	return cmd
}

// saveLoginResult persists the freshly-minted API key + identity hints to the active config
// profile (creates a "default" profile when none is selected). Mirrors what `auth login
// --api-key` does today; also bumps the profile's organization/project pointers when the
// caller has them.
func saveLoginResult(cmd *cobra.Command, opts *rootOptions, endpoint, principal, secret, orgName, projectName string) error {
	if strings.TrimSpace(secret) == "" {
		return errors.New("server returned no API key secret")
	}
	cfg, err := config.Load(opts.configPath)
	if err != nil {
		return err
	}
	name := loginProfile(opts, cfg)
	prof := cfg.Profiles[name]
	if prof == nil {
		prof = &config.Profile{}
		cfg.Profiles[name] = prof
	}
	prof.Endpoint = endpoint
	prof.APIKey = secret
	if strings.TrimSpace(orgName) != "" {
		prof.Organization = orgName
	}
	if strings.TrimSpace(projectName) != "" {
		prof.Project = projectName
	}
	removed, checkErr := dropOthersDefaults(cmd.Context(), prof, opts.userAgentString())
	if cfg.CurrentProfile == "" {
		cfg.CurrentProfile = name
	}
	if err := config.Save(opts.configPath, cfg); err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Logged in as %s. Credentials saved to profile %q.\n", principal, name)
	switch {
	case checkErr != nil:
		fmt.Fprintf(cmd.ErrOrStderr(), "Could not check whether you can use the organization and project saved in this profile: %s\n", errorText(checkErr))
	case removed:
		fmt.Fprintln(cmd.ErrOrStderr(), "The organization and project saved in this profile were another account's, and are removed from it. Choose yours with `metalhost init`.")
	}
	return nil
}

// dropOthersDefaults removes the organization and project of a profile when the account that signed
// in has no access to them. It reports whether it removed them.
func dropOthersDefaults(ctx context.Context, prof *config.Profile, userAgent string) (bool, error) {
	var orgs []string
	if prof.Organization != "" {
		orgs = append(orgs, "organizations/"+lastSegment(prof.Organization))
	}
	if org := organizationIn(prof.Project); org != "" {
		orgs = append(orgs, org)
	}
	if len(orgs) == 0 {
		return false, nil
	}
	id, err := callerIdentity(ctx, prof.Endpoint, prof.APIKey, userAgent)
	if err != nil {
		return false, err
	}
	// Staff also reach organizations they are not a member of.
	others := func(org string) bool { return !slices.Contains(id.GetAccessibleOrganizations(), org) }
	if len(id.GetStaffPermissions()) > 0 || !slices.ContainsFunc(orgs, others) {
		return false, nil
	}
	prof.Organization, prof.Project = "", ""
	return true, nil
}

// organizationIn is the organization in a project's full name, or "".
func organizationIn(project string) string {
	org, _, found := strings.Cut(project, "/projects/")
	if !found {
		return ""
	}
	return org
}

// callerIdentity asks the API whose key apiKey is.
func callerIdentity(ctx context.Context, endpoint, apiKey, userAgent string) (*iamv1.GetCallerIdentityResponse, error) {
	cfg := apiConfig(endpoint, apiKey, userAgent)
	resp, err := iamv1connect.NewIamServiceClient(cfg.Client(), cfg.BaseURL()).GetCallerIdentity(ctx, connect.NewRequest(&iamv1.GetCallerIdentityRequest{}))
	if err != nil {
		return nil, err
	}
	return resp.Msg, nil
}

// apiConfig is for requests made before there is a profile to take them from.
func apiConfig(endpoint, apiKey, userAgent string) metalhost.Config {
	return metalhost.Config{Endpoint: endpoint, APIKey: apiKey, HTTPClient: apiHTTPClient(apiKey, userAgent), UserAgent: userAgent}
}

// iamClientForEndpoint builds an unauthenticated IAM client. Used for signup / verify / login
// where there's no API key yet — the shared commandContext path requires one.
func iamClientForEndpoint(endpoint, userAgent string) iamv1connect.IamServiceClient {
	cfg := apiConfig(endpoint, "", userAgent)
	return iamv1connect.NewIamServiceClient(cfg.Client(), cfg.BaseURL())
}

// loopback bundles the localhost listener + the captured (code, state) so loopback OIDC flows
// can be expressed as start → wait → shutdown without leaking goroutines.
type loopback struct {
	listener    net.Listener
	server      *http.Server
	redirectURI string
	resultCh    chan loopbackResult
}

type loopbackResult struct {
	code, state string
	err         error
}

func startLoopbackListener(ctx context.Context) (*loopback, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("loopback listen: %w", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	lb := &loopback{
		listener:    ln,
		redirectURI: fmt.Sprintf("http://127.0.0.1:%d/callback", port),
		resultCh:    make(chan loopbackResult, 1),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		params := r.URL.Query()
		code := params.Get("code")
		state := params.Get("state")
		errParam := params.Get("error")
		if errParam != "" {
			lb.resultCh <- loopbackResult{err: fmt.Errorf("provider returned error: %s — %s", errParam, params.Get("error_description"))}
			http.Error(w, "authentication failed: "+errParam, http.StatusBadRequest)
			return
		}
		if code == "" || state == "" {
			lb.resultCh <- loopbackResult{err: errors.New("provider redirect missing code or state")}
			http.Error(w, "missing code/state", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><body style="font-family:system-ui;text-align:center;padding:4em">
<h2>Signed in.</h2><p>You can close this tab and return to your terminal.</p>
</body></html>`))
		lb.resultCh <- loopbackResult{code: code, state: state}
	})
	lb.server = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = lb.server.Serve(ln) }()
	_ = ctx
	return lb, nil
}

func (l *loopback) wait(ctx context.Context) (string, string, error) {
	select {
	case res := <-l.resultCh:
		return res.code, res.state, res.err
	case <-ctx.Done():
		return "", "", ctx.Err()
	case <-time.After(loopbackTimeout):
		return "", "", errors.New("timed out waiting for browser redirect")
	}
}

func (l *loopback) shutdown() {
	if l == nil || l.server == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()
	_ = l.server.Shutdown(ctx)
}

// promptReader is the shared bufio.Reader used by interactive prompts within a single command
// invocation. We MUST share one reader across prompts: each bufio.Reader has its own internal
// buffer, so creating one per prompt drops piped lines after the first into the discarded
// buffer. Lazily initialized per command via newPromptReader.
type promptReader struct {
	r *bufio.Reader
	w *cobra.Command
}

func newPromptReader(cmd *cobra.Command) *promptReader {
	return &promptReader{r: bufio.NewReader(cmd.InOrStdin()), w: cmd}
}

// readLine returns one line from the shared reader, with the prompt written to stderr so
// stdout (often used for the saved-credential message) stays clean.
func (p *promptReader) readLine(prompt string) string {
	fmt.Fprint(p.w.ErrOrStderr(), prompt)
	line, _ := p.r.ReadString('\n')
	return strings.TrimRight(line, "\r\n")
}

// readPassword reads a password from /dev/tty without echoing, falling back to a line on the
// shared reader when stdin isn't a TTY (CI / piped). Both branches print the prompt to stderr.
func (p *promptReader) readPassword(prompt string) (string, error) {
	fmt.Fprint(p.w.ErrOrStderr(), prompt)
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		line, err := p.r.ReadString('\n')
		if err != nil && err.Error() != "EOF" {
			return "", err
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	pw, err := term.ReadPassword(fd)
	fmt.Fprintln(p.w.ErrOrStderr())
	if err != nil {
		return "", err
	}
	return string(pw), nil
}

// secretOr is the value of a flag that stays in the shell history when it is typed there: the flag's
// if it was given, and else what is typed at the hidden prompt or piped in.
func (p *promptReader) secretOr(value, prompt, flag string) (string, error) {
	if value != "" {
		return value, nil
	}
	value, err := p.readPassword(prompt)
	if err != nil {
		return "", err
	}
	if value == "" {
		return "", refuse("nothing was typed; type it at the prompt, pipe it in, or pass --%s", flag)
	}
	return value, nil
}

// newPassword is secretOr for a password that is about to replace another one: at a terminal it is
// asked twice, because nobody sees what is typed.
func (p *promptReader) newPassword(value, flag string) (string, error) {
	typed := value == "" && stdinIsTerminal(p.w)
	value, err := p.secretOr(value, "New password (input hidden): ", flag)
	if err != nil || !typed {
		return value, err
	}
	again, err := p.readPassword("New password again: ")
	if err != nil {
		return "", err
	}
	if again != value {
		return "", refuse("the two passwords are not the same; nothing was changed")
	}
	return value, nil
}

// promptIfEmpty falls back to readLine when the flag-supplied value is empty.
func (p *promptReader) promptIfEmpty(existing, prompt string) string {
	if strings.TrimSpace(existing) != "" {
		return existing
	}
	return p.readLine(prompt)
}

// openBrowser launches the default browser on the user's OS for the given URL. Best-effort —
// callers should print the URL anyway so a headless / SSH session can copy-paste it. A variable
// so tests open nothing.
var openBrowser = func(target string) error {
	if _, err := url.Parse(target); err != nil {
		return err
	}
	var c *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		c = exec.Command("open", target)
	case "windows":
		c = exec.Command("rundll32", "url.dll,FileProtocolHandler", target)
	default:
		c = exec.Command("xdg-open", target)
	}
	return c.Start()
}
