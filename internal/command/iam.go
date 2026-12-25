package command

import (
	"fmt"
	"slices"
	"strings"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	"github.com/AES-Services/metalhost-cli/internal/config"
	iamv1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/iam/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/aes/iam/v1/iamv1connect"
)

func newIAMCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "iam", Short: "Identity, API keys, members, sessions, MFA"}
	cmd.AddCommand(
		newAPIKeysCommand(opts),
		newMembersCommand(opts),
		newSessionsCommand(opts),
		newMFACommand(opts),
		newInvitesCommand(opts),
		newUserCommand(opts),
		newPasswordCommand(opts),
		newNotificationsCommand(opts),
		newSshKeyImportCommand(opts),
	)
	return cmd
}

// writeSecret prints the answer to a command that made a secret, which is shown only this once. With
// --quiet the secret is all that is printed, so that KEY=$(metalhost … -q) holds it.
func writeSecret(cc *commandContext, msg proto.Message, secrets ...string) error {
	if cc.profile.Format != "name" {
		return cc.write(msg)
	}
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		if _, err := fmt.Fprintln(cc.root.stdout(), secret); err != nil {
			return err
		}
	}
	return nil
}

// writeDone reports a change that is answered with an empty message: in words to a person, and as
// the message itself to a script.
func writeDone(cc *commandContext, msg proto.Message, format string, args ...any) error {
	if !cc.tableFormat() {
		return cc.write(msg)
	}
	_, err := fmt.Fprintf(cc.root.stdout(), format+"\n", args...)
	return err
}

func notFound(format string, args ...any) error {
	return &exitError{code: exitNotFound, message: fmt.Sprintf(format, args...)}
}

func addYesFlag(cmd *cobra.Command, yes *bool) {
	cmd.Flags().BoolVar(yes, "yes", false, "skip the question")
}

func newAPIKeysCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "keys", Aliases: []string{"api-keys"}, Short: "Manage API keys"}
	var pages pageFlags
	list := &cobra.Command{Use: "list", Short: "List API keys", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		return doList(cmd, ctx, client.ListApiKeys, &iamv1.ListApiKeysRequest{PageSize: effectivePageSize(pages), PageToken: pages.pageToken}, pages.all)
	}}
	addPageFlags(list, &pages)
	cmd.AddCommand(list)

	var displayName, project string
	var projectScoped bool
	create := &cobra.Command{Use: "create", Short: "Create API key (shown only once; with --quiet, only the key is printed)", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		if project == "" {
			project = ctx.profile.Project
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		resp, err := client.CreateApiKey(cmd.Context(), connect.NewRequest(&iamv1.CreateApiKeyRequest{DisplayName: displayName, DefaultProject: project, ProjectScoped: projectScoped}))
		if err != nil {
			return err
		}
		return writeSecret(ctx, resp.Msg, resp.Msg.GetSecret())
	}}
	create.Flags().StringVar(&displayName, "display-name", "", "display name")
	create.Flags().StringVar(&project, "project", "", "default project")
	create.Flags().BoolVar(&projectScoped, "project-scoped", false, "lock this key to the default project only")
	cmd.AddCommand(create)

	var revokeYes bool
	revoke := &cobra.Command{Use: "revoke ID", Short: "Revoke an API key", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		if err := askAtTerminal(cmd, revokeYes, fmt.Sprintf("Revoking API key %s: it stops working at once, everywhere it is used, and cannot be brought back.", args[0]), "Revoke it?"); err != nil {
			return err
		}
		resp, err := client.RevokeApiKey(cmd.Context(), connect.NewRequest(&iamv1.RevokeApiKeyRequest{Name: args[0]}))
		if err != nil {
			return err
		}
		return writeDone(ctx, resp.Msg, "Revoked API key %s.", args[0])
	}}
	addYesFlag(revoke, &revokeYes)
	cmd.AddCommand(revoke)

	var rotateDisplayName string
	var rotateYes bool
	rotate := &cobra.Command{Use: "rotate KEY_PREFIX", Short: "Replace an API key with a new one (shown only once; with --quiet, only the key is printed)", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		if err := askAtTerminal(cmd, rotateYes, fmt.Sprintf("Replacing the API key that starts with %s: it stops working at once, everywhere it is used.", args[0]), "Replace it?"); err != nil {
			return err
		}
		resp, err := client.RotateApiKey(cmd.Context(), connect.NewRequest(&iamv1.RotateApiKeyRequest{KeyPrefix: args[0], DisplayName: rotateDisplayName}))
		if err != nil {
			return err
		}
		if strings.HasPrefix(ctx.profile.APIKey, resp.Msg.GetRevokedKeyPrefix()) && resp.Msg.GetRevokedKeyPrefix() != "" {
			fmt.Fprintln(cmd.ErrOrStderr(), "This was the key you are signed in with here. Set METALHOST_API_KEY to the new one and save it with `metalhost auth login --api-key`.")
		}
		return writeSecret(ctx, resp.Msg, resp.Msg.GetNewSecret())
	}}
	addYesFlag(rotate, &rotateYes)
	rotate.Flags().StringVar(&rotateDisplayName, "display-name", "", "display name override for the rotated key")
	cmd.AddCommand(rotate)

	return cmd
}

func newMembersCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "members", Aliases: []string{"member"}, Short: "Manage organization members"}
	var pages pageFlags
	var org string
	list := &cobra.Command{Use: "list", Short: "List org members", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		orgName, err := requireOrg(ctx, org)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		return doList(cmd, ctx, client.ListOrgMembers, &iamv1.ListOrgMembersRequest{OrganizationName: orgName, PageSize: effectivePageSize(pages), PageToken: pages.pageToken}, pages.all)
	}}
	addPageFlags(list, &pages)
	list.Flags().StringVar(&org, "org", "", "organization (defaults to --org / profile / METALHOST_ORGANIZATION)")
	cmd.AddCommand(list)

	var inviteOrg, email, role, displayName string
	invite := &cobra.Command{Use: "invite", Short: "Invite a member by email", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		orgName, err := requireOrg(ctx, inviteOrg)
		if err != nil {
			return err
		}
		if strings.TrimSpace(email) == "" {
			return refuse("--email is required")
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		resp, err := client.InviteOrgMember(cmd.Context(), connect.NewRequest(&iamv1.InviteOrgMemberRequest{OrganizationName: orgName, Email: email, Role: role, DisplayName: displayName}))
		if err != nil {
			return err
		}
		return writeSecret(ctx, resp.Msg, resp.Msg.GetAcceptToken())
	}}
	invite.Flags().StringVar(&inviteOrg, "org", "", "organization (defaults to --org / profile / METALHOST_ORGANIZATION)")
	invite.Flags().StringVar(&email, "email", "", "email address of the person (required)")
	invite.Flags().StringVar(&role, "role", "viewer", "viewer | editor | admin")
	invite.Flags().StringVar(&displayName, "display-name", "", "display name")
	cmd.AddCommand(invite)

	var roleOrg, principal, newRole string
	updateRole := &cobra.Command{Use: "update-role", Short: "Change a member's role", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		orgName, err := requireOrg(ctx, roleOrg)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		if newRole == "" {
			return refuse("--role is required: viewer, editor or admin")
		}
		member, err := findMember(cmd, client, orgName, principal)
		if err != nil {
			return err
		}
		resp, err := client.UpdateOrgMemberRole(cmd.Context(), connect.NewRequest(&iamv1.UpdateOrgMemberRoleRequest{OrganizationName: orgName, Principal: member.GetPrincipal(), Role: newRole}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}}
	updateRole.Flags().StringVar(&roleOrg, "org", "", "organization (defaults to --org / profile / METALHOST_ORGANIZATION)")
	updateRole.Flags().StringVar(&principal, "principal", "", memberHelp)
	updateRole.Flags().StringVar(&newRole, "role", "", "viewer | editor | admin (required)")
	cmd.AddCommand(updateRole)

	var removeOrg, removePrincipal string
	var removeYes bool
	remove := &cobra.Command{Use: "remove", Short: "Remove a member from an org", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		orgName, err := requireOrg(ctx, removeOrg)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		member, err := findMember(cmd, client, orgName, removePrincipal)
		if err != nil {
			return err
		}
		who := member.GetPrincipal()
		if member.GetEmail() != "" {
			who += " (" + member.GetEmail() + ")"
		}
		if err := askAtTerminal(cmd, removeYes, fmt.Sprintf("Removing %s from %s: they lose access to it and to all its projects.", who, orgName), "Remove them?"); err != nil {
			return err
		}
		resp, err := client.RemoveOrgMember(cmd.Context(), connect.NewRequest(&iamv1.RemoveOrgMemberRequest{OrganizationName: orgName, Principal: member.GetPrincipal()}))
		if err != nil {
			return err
		}
		return writeDone(ctx, resp.Msg, "Removed %s from %s.", who, orgName)
	}}
	addYesFlag(remove, &removeYes)
	remove.Flags().StringVar(&removeOrg, "org", "", "organization (defaults to --org / profile / METALHOST_ORGANIZATION)")
	remove.Flags().StringVar(&removePrincipal, "principal", "", memberHelp)
	cmd.AddCommand(remove)

	return cmd
}

const memberHelp = "the member, as users/NAME or as an email address (required)"

// findMember finds a member of an organization by principal or email address. Removing somebody who
// is no member is answered like a removal, so a typo has to be noticed here.
func findMember(cmd *cobra.Command, client iamv1connect.IamServiceClient, org, who string) (*iamv1.OrgMember, error) {
	who = strings.TrimSpace(who)
	if who == "" {
		return nil, refuse("--principal is required: users/NAME or an email address, from `metalhost iam members list`")
	}
	all, err := invokeList(cmd, client.ListOrgMembers, &iamv1.ListOrgMembersRequest{OrganizationName: org, PageSize: 100}, true)
	if err != nil {
		return nil, err
	}
	for _, m := range all.(*iamv1.ListOrgMembersResponse).GetOrgMembers() {
		if m.GetPrincipal() == who || strings.EqualFold(m.GetEmail(), who) {
			return m, nil
		}
	}
	return nil, notFound("%s is not a member of %s. See who is with `metalhost iam members list`", who, org)
}

func newSessionsCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "sessions", Short: "Manage auth sessions"}
	cmd.AddCommand(&cobra.Command{Use: "list", Short: "List sessions", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		resp, err := client.ListSessions(cmd.Context(), connect.NewRequest(&iamv1.ListSessionsRequest{}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}})
	cmd.AddCommand(&cobra.Command{Use: "revoke SESSION_ID", Short: "Revoke a session", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		resp, err := client.RevokeSession(cmd.Context(), connect.NewRequest(&iamv1.RevokeSessionRequest{Name: args[0]}))
		if err != nil {
			return err
		}
		return writeDone(ctx, resp.Msg, "Revoked session %s.", args[0])
	}})
	var othersYes bool
	others := &cobra.Command{Use: "revoke-others", Short: "Revoke every session except the calling one", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		if err := askAtTerminal(cmd, othersYes, "Signing out every other session of yours: browsers and other machines have to sign in again. This one stays.", "Sign them out?"); err != nil {
			return err
		}
		return do(cmd, ctx, client.RevokeAllOtherSessions, &iamv1.RevokeAllOtherSessionsRequest{})
	}}
	addYesFlag(others, &othersYes)
	cmd.AddCommand(others)

	var logoutYes bool
	logout := &cobra.Command{Use: "logout", Short: "Sign out here: revoke the API key in use, and remove it from the profile", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		if err := askAtTerminal(cmd, logoutYes, "Signing out revokes the API key you are signed in with here. It stops working at once, everywhere it is used, and cannot be brought back.", "Revoke it?"); err != nil {
			return err
		}
		resp, err := client.Logout(cmd.Context(), connect.NewRequest(&iamv1.LogoutRequest{}))
		if err != nil {
			return err
		}
		if err := forgetKey(opts, ctx.config, ctx.profile.APIKey); err != nil {
			return fmt.Errorf("the API key is revoked, but it could not be removed from the config file: %w", err)
		}
		return writeDone(ctx, resp.Msg, "Signed out. The API key is revoked.")
	}}
	addYesFlag(logout, &logoutYes)
	cmd.AddCommand(logout)
	return cmd
}

// forgetKey removes a revoked API key from every profile that has it.
func forgetKey(opts *rootOptions, cfg *config.File, key string) error {
	changed := false
	for _, prof := range cfg.Profiles {
		if prof != nil && key != "" && prof.APIKey == key {
			prof.APIKey, changed = "", true
		}
	}
	if !changed {
		return nil
	}
	return config.Save(opts.configPath, cfg)
}

func newMFACommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "mfa", Short: "Manage MFA (TOTP) devices"}

	cmd.AddCommand(&cobra.Command{Use: "list", Short: "List MFA devices", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		resp, err := client.ListMFADevices(cmd.Context(), connect.NewRequest(&iamv1.ListMFADevicesRequest{}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}})

	var enrollDisplay string
	enroll := &cobra.Command{Use: "enroll", Short: "Start TOTP enrollment (returns provisioning URI / QR seed)", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		resp, err := client.EnrollMFA(cmd.Context(), connect.NewRequest(&iamv1.EnrollMFARequest{DisplayName: enrollDisplay}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}}
	enroll.Flags().StringVar(&enrollDisplay, "display-name", "", "label for this device (e.g. 'iPhone 15')")
	cmd.AddCommand(enroll)

	var verifyCode string
	verify := &cobra.Command{Use: "verify NAME", Short: "Confirm an MFA enrollment with a code (shows your recovery codes, only once)", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		if verifyCode = strings.TrimSpace(newPromptReader(cmd).promptIfEmpty(verifyCode, "6-digit code: ")); verifyCode == "" {
			return refuse("the 6-digit code of the authenticator app is required")
		}
		resp, err := client.VerifyMFAEnrollment(cmd.Context(), connect.NewRequest(&iamv1.VerifyMFAEnrollmentRequest{Name: args[0], TotpCode: verifyCode}))
		if err != nil {
			return err
		}
		if len(resp.Msg.GetRecoveryCodes()) > 0 {
			fmt.Fprintln(cmd.ErrOrStderr(), "Keep these recovery codes somewhere safe. Each one signs you in once if you lose your authenticator, and they are not shown again.")
		}
		return writeSecret(ctx, resp.Msg, resp.Msg.GetRecoveryCodes()...)
	}}
	verify.Flags().StringVar(&verifyCode, "code", "", "6-digit code from the authenticator app (you are asked when you leave it out)")
	cmd.AddCommand(verify)

	var revokeYes bool
	revoke := &cobra.Command{Use: "revoke NAME", Short: "Revoke an MFA device", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		found, err := client.ListMFADevices(cmd.Context(), connect.NewRequest(&iamv1.ListMFADevicesRequest{}))
		if err != nil {
			return err
		}
		// Revoking a device that does not exist is answered like one that was revoked.
		var device *iamv1.MFADevice
		active := 0
		for _, d := range found.Msg.GetMfaDevices() {
			if lastSegment(d.GetName()) == lastSegment(args[0]) {
				device = d
			}
			if d.GetState() == "ACTIVE" {
				active++
			}
		}
		if device == nil {
			return notFound("you have no MFA device %s. See yours with `metalhost iam mfa list`", args[0])
		}
		notice := fmt.Sprintf("Revoking MFA device %s: its codes stop working.", describeName(device.GetName(), device.GetDisplayName()))
		if device.GetState() == "ACTIVE" && active == 1 {
			notice += " It is your only one, so signing in no longer asks for a code, and organizations that require MFA refuse you."
		}
		if err := askAtTerminal(cmd, revokeYes, notice, "Revoke it?"); err != nil {
			return err
		}
		resp, err := client.RevokeMFADevice(cmd.Context(), connect.NewRequest(&iamv1.RevokeMFADeviceRequest{Name: device.GetName()}))
		if err != nil {
			return err
		}
		return writeDone(ctx, resp.Msg, "Revoked MFA device %s.", device.GetName())
	}}
	addYesFlag(revoke, &revokeYes)
	cmd.AddCommand(revoke)

	return cmd
}

func newInvitesCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "invites", Aliases: []string{"invite"}, Short: "List, accept, and revoke org invites"}

	var pages pageFlags
	var listOrg string
	list := &cobra.Command{Use: "list", Short: "List pending invites for an org", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		orgName, err := requireOrg(ctx, listOrg)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		return doList(cmd, ctx, client.ListPendingInvites, &iamv1.ListPendingInvitesRequest{OrganizationName: orgName, PageSize: effectivePageSize(pages), PageToken: pages.pageToken}, pages.all)
	}}
	addPageFlags(list, &pages)
	list.Flags().StringVar(&listOrg, "org", "", "organization (defaults to --org / profile / METALHOST_ORGANIZATION)")
	cmd.AddCommand(list)

	var acceptToken string
	accept := &cobra.Command{Use: "accept", Short: "Accept an invite token", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		resp, err := client.AcceptInvite(cmd.Context(), connect.NewRequest(&iamv1.AcceptInviteRequest{AcceptToken: acceptToken}))
		if err != nil {
			return err
		}
		if resp.Msg.GetNeedsCredentials() {
			fmt.Fprintln(cmd.ErrOrStderr(), "This API key is the only way into the account so far. Save it, then set a password with `metalhost iam password set-initial`.")
		}
		return writeSecret(ctx, resp.Msg, resp.Msg.GetSecret())
	}}
	accept.Flags().StringVar(&acceptToken, "token", "", "accept token from the invite email (required)")
	cmd.AddCommand(accept)

	var revokeOrg, revokeInviteID string
	revoke := &cobra.Command{Use: "revoke", Short: "Revoke a pending invite", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		orgName, err := requireOrg(ctx, revokeOrg)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		if revokeInviteID == "" {
			return refuse("--invite-id is required, from `metalhost iam invites list`")
		}
		// Revoking an invite that does not exist is answered like one that was revoked.
		all, err := invokeList(cmd, client.ListPendingInvites, &iamv1.ListPendingInvitesRequest{OrganizationName: orgName, PageSize: 100}, true)
		if err != nil {
			return err
		}
		pending := all.(*iamv1.ListPendingInvitesResponse).GetInvites()
		i := slices.IndexFunc(pending, func(v *iamv1.PendingInvite) bool { return v.GetId() == revokeInviteID })
		if i < 0 {
			return notFound("%s has no pending invite %s. See them with `metalhost iam invites list`", orgName, revokeInviteID)
		}
		resp, err := client.RevokeInvite(cmd.Context(), connect.NewRequest(&iamv1.RevokeInviteRequest{OrganizationName: orgName, InviteId: revokeInviteID}))
		if err != nil {
			return err
		}
		return writeDone(ctx, resp.Msg, "Revoked the invite of %s.", pending[i].GetEmail())
	}}
	revoke.Flags().StringVar(&revokeOrg, "org", "", "organization (defaults to --org / profile / METALHOST_ORGANIZATION)")
	revoke.Flags().StringVar(&revokeInviteID, "invite-id", "", `invite ID, as "metalhost iam invites list" shows it (required)`)
	cmd.AddCommand(revoke)

	// Invites addressed to the signed-in user (the recipient side), distinct from the org-admin
	// `list`/`revoke` above which act on a single org's pending invites.
	cmd.AddCommand(&cobra.Command{Use: "mine", Short: "List invites addressed to you across all orgs", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		resp, err := client.ListMyInvites(cmd.Context(), connect.NewRequest(&iamv1.ListMyInvitesRequest{}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}})

	cmd.AddCommand(&cobra.Command{Use: "accept-mine INVITE_ID", Short: "Accept an invite addressed to you (by id, from `invites mine`)", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		resp, err := client.AcceptMyInvite(cmd.Context(), connect.NewRequest(&iamv1.AcceptMyInviteRequest{InviteId: args[0]}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}})

	cmd.AddCommand(&cobra.Command{Use: "decline INVITE_ID", Short: "Decline an invite addressed to you (by id, from `invites mine`)", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		if _, err := client.DeclineMyInvite(cmd.Context(), connect.NewRequest(&iamv1.DeclineMyInviteRequest{InviteId: args[0]})); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Declined invite %s\n", args[0])
		return nil
	}})

	return cmd
}

func newUserCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "user", Short: "Manage your user record"}

	cmd.AddCommand(&cobra.Command{Use: "get [NAME]", Short: "Get user (no NAME = caller)", Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		name := ""
		if len(args) == 1 {
			name = args[0]
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		resp, err := client.GetUser(cmd.Context(), connect.NewRequest(&iamv1.GetUserRequest{Name: name}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}})

	var updateDisplay string
	update := &cobra.Command{Use: "update NAME", Short: "Update user display name", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		if !cmd.Flags().Changed("display-name") {
			return refuse("--display-name is required")
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		resp, err := client.UpdateUser(cmd.Context(), connect.NewRequest(&iamv1.UpdateUserRequest{Name: args[0], DisplayName: &updateDisplay}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}}
	update.Flags().StringVar(&updateDisplay, "display-name", "", "new display name (required)")
	cmd.AddCommand(update)

	var emailNew string
	var emailYes bool
	emailReq := &cobra.Command{Use: "request-email-change", Short: "Change the email address you sign in with, at once (the old address gets a notice)", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		if strings.TrimSpace(emailNew) == "" {
			return refuse("--new-email is required")
		}
		notice := fmt.Sprintf("From now on you sign in with %s. The address is not checked: with a typo in it you cannot reset your password by email.", emailNew)
		if err := askAtTerminal(cmd, emailYes, notice, "Change it?"); err != nil {
			return err
		}
		resp, err := client.RequestEmailChange(cmd.Context(), connect.NewRequest(&iamv1.RequestEmailChangeRequest{NewEmail: emailNew}))
		if err != nil {
			return err
		}
		return writeDone(ctx, resp.Msg, "You now sign in with %s.", emailNew)
	}}
	addYesFlag(emailReq, &emailYes)
	emailReq.Flags().StringVar(&emailNew, "new-email", "", "new email address (required)")
	cmd.AddCommand(emailReq)

	return cmd
}

const hiddenPromptHelp = "stays in your shell history: leave it out to be asked, or pipe it in"

func newPasswordCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "password", Short: "Change / reset password"}

	var curr, next string
	change := &cobra.Command{Use: "change", Short: "Change password (requires current password)", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		pr := newPromptReader(cmd)
		if curr, err = pr.secretOr(curr, "Current password (input hidden): ", "current"); err != nil {
			return err
		}
		if next, err = pr.newPassword(next, "new"); err != nil {
			return err
		}
		resp, err := client.ChangePassword(cmd.Context(), connect.NewRequest(&iamv1.ChangePasswordRequest{CurrentPassword: curr, NewPassword: next}))
		if err != nil {
			return err
		}
		return writeDone(ctx, resp.Msg, "Password changed.")
	}}
	change.Flags().StringVar(&curr, "current", "", "current password ("+hiddenPromptHelp+")")
	change.Flags().StringVar(&next, "new", "", "new password ("+hiddenPromptHelp+")")
	cmd.AddCommand(change)

	var setInit string
	setInitial := &cobra.Command{Use: "set-initial", Short: "Set a first password (for an account that signs in with Google or GitHub)", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		if setInit, err = newPromptReader(cmd).newPassword(setInit, "new"); err != nil {
			return err
		}
		resp, err := client.SetInitialPassword(cmd.Context(), connect.NewRequest(&iamv1.SetInitialPasswordRequest{NewPassword: setInit}))
		if err != nil {
			return err
		}
		return writeDone(ctx, resp.Msg, "Password set.")
	}}
	setInitial.Flags().StringVar(&setInit, "new", "", "new password ("+hiddenPromptHelp+")")
	cmd.AddCommand(setInitial)

	var resetEmail string
	requestReset := &cobra.Command{Use: "forgot", Short: "Send a password-reset email", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		if strings.TrimSpace(resetEmail) == "" {
			return refuse("--email is required")
		}
		resp, err := client.RequestPasswordReset(cmd.Context(), connect.NewRequest(&iamv1.RequestPasswordResetRequest{Email: resetEmail}))
		if err != nil {
			return err
		}
		return writeDone(ctx, resp.Msg, "If %s has an account with a password, an email with a reset token is on its way.", resetEmail)
	}}
	requestReset.Flags().StringVar(&resetEmail, "email", "", "account email (required)")
	cmd.AddCommand(requestReset)

	var resetToken, resetNew string
	var resetYes bool
	reset := &cobra.Command{Use: "reset", Short: "Reset password with a token from the email (revokes all your API keys)", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		if err := askAtTerminal(cmd, resetYes, "Resetting the password signs you out everywhere and revokes every API key you have made, also the ones your scripts use.", "Reset it?"); err != nil {
			return err
		}
		pr := newPromptReader(cmd)
		if resetToken, err = pr.secretOr(resetToken, "Reset token from the email (input hidden): ", "token"); err != nil {
			return err
		}
		if resetNew, err = pr.newPassword(resetNew, "new"); err != nil {
			return err
		}
		resp, err := client.ResetPassword(cmd.Context(), connect.NewRequest(&iamv1.ResetPasswordRequest{Token: resetToken, NewPassword: resetNew}))
		if err != nil {
			return err
		}
		return writeDone(ctx, resp.Msg, "Password reset. Sign in again with `metalhost auth login --email EMAIL`.")
	}}
	addYesFlag(reset, &resetYes)
	reset.Flags().StringVar(&resetToken, "token", "", "reset token from the email ("+hiddenPromptHelp+")")
	reset.Flags().StringVar(&resetNew, "new", "", "new password ("+hiddenPromptHelp+")")
	cmd.AddCommand(reset)

	return cmd
}

func newNotificationsCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "notifications", Aliases: []string{"notifs"}, Short: "Bell-icon notification feed"}

	var pages pageFlags
	var listOrg string
	list := &cobra.Command{Use: "list", Short: "List notifications for an org", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		return doList(cmd, ctx, client.ListNotifications, &iamv1.ListNotificationsRequest{OrganizationName: orgOrDefault(ctx, listOrg), PageSize: effectivePageSize(pages), PageToken: pages.pageToken}, pages.all)
	}}
	addPageFlags(list, &pages)
	list.Flags().StringVar(&listOrg, "org", "", "organization (defaults to --org / profile / METALHOST_ORGANIZATION, else your first one)")
	cmd.AddCommand(list)

	var markOrg string
	var markIDs []string
	var markAll bool
	mark := &cobra.Command{Use: "mark-read", Short: "Mark notifications as read", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		if !markAll && len(markIDs) == 0 {
			return refuse("say which ones: --id ID, or --all")
		}
		resp, err := client.MarkNotificationsRead(cmd.Context(), connect.NewRequest(&iamv1.MarkNotificationsReadRequest{OrganizationName: orgOrDefault(ctx, markOrg), NotificationIds: markIDs, MarkAll: markAll}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}}
	mark.Flags().StringVar(&markOrg, "org", "", "organization (defaults to --org / profile / METALHOST_ORGANIZATION, else your first one)")
	mark.Flags().StringSliceVar(&markIDs, "id", nil, "specific notification ids (repeatable)")
	mark.Flags().BoolVar(&markAll, "all", false, "mark every visible notification read")
	cmd.AddCommand(mark)

	return cmd
}

func newSshKeyImportCommand(opts *rootOptions) *cobra.Command {
	var project, username string
	var useLinked bool
	var prefix string
	cmd := &cobra.Command{Use: "import-github-ssh-keys", Short: "Bulk-import a GitHub user's public SSH keys into a project", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		projectName, err := requireProject(ctx, project)
		if err != nil {
			return err
		}
		client, err := ctx.iamClient()
		if err != nil {
			return err
		}
		resp, err := client.ImportGitHubSshKeys(cmd.Context(), connect.NewRequest(&iamv1.ImportGitHubSshKeysRequest{
			ProjectName:       projectName,
			GithubUsername:    username,
			UseLinkedIdentity: useLinked,
			DisplayNamePrefix: prefix,
		}))
		if err != nil {
			return err
		}
		return ctx.write(resp.Msg)
	}}
	cmd.Flags().StringVar(&project, "project", "", "destination project (defaults to active project)")
	cmd.Flags().StringVar(&username, "github-username", "", "GitHub username (required unless --use-linked-identity)")
	cmd.Flags().BoolVar(&useLinked, "use-linked-identity", false, "resolve username from caller's linked OIDC identity")
	cmd.Flags().StringVar(&prefix, "display-name-prefix", "", "display-name prefix for the imported keys (default 'github-<username>-')")
	return cmd
}
