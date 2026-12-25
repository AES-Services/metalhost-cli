package command

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"

	"github.com/AES-Services/metalhost-cli/internal/config"
	iamv1 "github.com/AES-Services/metalhost-sdk/gen/go/aes/iam/v1"
	"github.com/AES-Services/metalhost-sdk/gen/go/aes/iam/v1/iamv1connect"
)

// productionEndpoint is the API of a profile that names no other.
const productionEndpoint = "https://api.metalhost.net"

// loginWithEnvAPIKey is `auth login --api-key`: it stores METALHOST_API_KEY in the profile that
// commands use, and in no other, once the API has accepted the key.
func loginWithEnvAPIKey(cmd *cobra.Command, opts *rootOptions) error {
	key := strings.TrimSpace(os.Getenv("METALHOST_API_KEY"))
	if key == "" {
		return errors.New("set METALHOST_API_KEY before running `metalhost auth login --api-key`")
	}
	cfg, err := config.Load(opts.configPath)
	if err != nil {
		return err
	}
	name, prof, err := profileForKey(cfg, opts.profile)
	if err != nil {
		return err
	}
	endpoint := cmp.Or(strings.TrimSpace(opts.endpoint), strings.TrimSpace(os.Getenv("METALHOST_ENDPOINT")), strings.TrimSpace(prof.Endpoint), productionEndpoint)
	if err := checkEndpoint(endpoint); err != nil {
		return err
	}
	owner, err := keyOwner(cmd.Context(), endpoint, key, opts.userAgentString())
	if err != nil {
		return &exitError{code: exitCodeFor(connect.CodeOf(err)), cause: err, message: fmt.Sprintf(
			"the key was not stored: %s did not confirm it (%s)", endpoint, errorText(err))}
	}

	var notices []string
	if (prof.Organization != "" || prof.Project != "") && !sameOwner(cmd.Context(), prof, endpoint, key, owner, opts.userAgentString()) {
		notices = append(notices, fmt.Sprintf("The key belongs to %s. The profile's organization and project were those of another account, so they were cleared.\n"+
			"Set them with `metalhost profile set %s --organization ORGANIZATION --project PROJECT`.", owner.GetPrincipal(), name))
		prof.Organization, prof.Project = "", ""
	}
	if prof.Endpoint != "" && prof.Endpoint != endpoint {
		notices = append(notices, fmt.Sprintf("The profile's endpoint is now %s, where the key was checked. It was %s.", endpoint, prof.Endpoint))
	}
	prof.APIKey, prof.Endpoint = key, endpoint
	cfg.Profiles[name] = prof
	if cfg.CurrentProfile == "" {
		cfg.CurrentProfile = name
	}
	if err := config.Save(opts.configPath, cfg); err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "stored API key for profile %q\n", name)
	for _, notice := range notices {
		fmt.Fprintln(cmd.ErrOrStderr(), notice)
	}
	return nil
}

// profileForKey is the profile that commands use, or a new one where there are none yet.
func profileForKey(cfg *config.File, given string) (string, *config.Profile, error) {
	name := cfg.ActiveName(given)
	if len(cfg.Profiles) == 0 {
		return cmp.Or(name, "default"), &config.Profile{}, nil
	}
	if name == "" {
		return "", nil, errors.New("select a profile first with `metalhost profile use NAME`")
	}
	prof := cfg.Profiles[name]
	if prof == nil {
		return "", nil, fmt.Errorf("%w: %s; make it with `metalhost profile create %s --endpoint URL`", config.ErrProfileNotFound, name, name)
	}
	return name, prof, nil
}

// keyOwner asks the API whose key it is.
func keyOwner(ctx context.Context, endpoint, key, userAgent string) (*iamv1.GetCallerIdentityResponse, error) {
	client := iamv1connect.NewIamServiceClient(apiHTTPClient(key, userAgent), strings.TrimRight(endpoint, "/"))
	resp, err := client.GetCallerIdentity(ctx, connect.NewRequest(&iamv1.GetCallerIdentityRequest{}))
	if err != nil {
		return nil, err
	}
	return resp.Msg, nil
}

// sameOwner reports whether the profile's organization and project still fit its new key. The key it
// replaces says whose they were. When it no longer can, because it expired or was revoked, they fit
// if the new owner is in the organization.
func sameOwner(ctx context.Context, prof *config.Profile, endpoint, key string, owner *iamv1.GetCallerIdentityResponse, userAgent string) bool {
	if prof.Endpoint != "" && strings.TrimRight(prof.Endpoint, "/") != strings.TrimRight(endpoint, "/") {
		return false
	}
	if prof.APIKey == key {
		return true
	}
	if prof.APIKey != "" {
		if before, err := keyOwner(ctx, endpoint, prof.APIKey, userAgent); err == nil {
			return before.GetPrincipal() == owner.GetPrincipal()
		}
	}
	return prof.Organization == "" || slices.ContainsFunc(owner.GetAccessibleOrganizations(), func(org string) bool {
		return lastSegment(org) == lastSegment(prof.Organization)
	})
}
