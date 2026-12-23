package command

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	outputfmt "github.com/AES-Services/metalhost-cli/internal/output"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	_ "github.com/AES-Services/metalhost-sdk/gen/go/aes/monitoring/v1"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
)

func newAutomationCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "automation", Short: "Scoped keys, service accounts, and GitHub trust policies"}
	cmd.AddCommand(observabilityRPC(opts, "capabilities", "aes.iam.v1.AutomationService", "ListCapabilities", false, false))
	for _, group := range []struct {
		name    string
		methods [][2]string
	}{
		{"accounts", [][2]string{{"list", "ListServiceAccounts"}, {"get", "GetServiceAccount"}, {"create", "CreateServiceAccount"}, {"update", "UpdateServiceAccount"}, {"state", "SetServiceAccountState"}, {"delete", "DeleteServiceAccount"}}},
		{"keys", [][2]string{{"list", "ListCredentials"}, {"create", "CreateCredential"}, {"rotate", "RotateCredential"}, {"revoke", "RevokeCredential"}}},
		{"github", [][2]string{{"list", "ListGitHubTrusts"}, {"create", "CreateGitHubTrust"}, {"update", "UpdateGitHubTrust"}, {"state", "SetGitHubTrustState"}, {"delete", "DeleteGitHubTrust"}}},
	} {
		sub := &cobra.Command{Use: group.name, Short: "Manage " + group.name + " using the public API contract"}
		for _, method := range group.methods {
			secret := group.name == "keys" && (method[0] == "create" || method[0] == "rotate")
			sub.AddCommand(observabilityRPC(opts, method[0], "aes.iam.v1.AutomationService", method[1], method[0] != "list" && method[0] != "get", secret))
		}
		cmd.AddCommand(sub)
	}
	return cmd
}

func newMonitoringCommand(opts *rootOptions) *cobra.Command {
	cmd := &cobra.Command{Use: "monitoring", Short: "Project metric capabilities, samples, rules, incidents, and destinations"}
	cmd.AddCommand(newMonitoringConfigCommand(opts), newPromQLCommand(opts))
	for _, method := range [][2]string{{"catalog", "ListMetricDescriptors"}, {"vms", "ListVMMonitoring"}, {"query", "QueryVMMonitoring"}} {
		cmd.AddCommand(observabilityRPC(opts, method[0], "aes.monitoring.v1.MonitoringService", method[1], false, false))
	}
	guest := &cobra.Command{Use: "guest", Short: "Optional guest monitoring enrollment (never automatically stops or starts a VM)", Long: "Inspect status first. Existing VMs without the identity device require an explicitly approved stop/start: stop using the compute command, wait for completion, enable with confirm_device_attachment=true, then explicitly start the VM. Prepared new VMs need no restart. Enrollment returns public installation configuration, not an API key. Revocation blocks ingestion but does not uninstall guest software."}
	for _, method := range [][2]string{{"status", "GetEnhancedMonitoring"}, {"enable", "EnableEnhancedMonitoring"}, {"set-paused", "SetEnhancedMonitoringPaused"}, {"revoke", "RevokeEnhancedMonitoring"}} {
		guest.AddCommand(observabilityRPC(opts, method[0], "aes.monitoring.v1.MonitoringService", method[1], method[0] != "status", false))
	}
	cmd.AddCommand(guest)
	for _, group := range []struct {
		name    string
		methods [][2]string
	}{
		{"rules", [][2]string{{"list", "ListAlertRules"}, {"save", "SaveAlertRule"}, {"delete", "DeleteAlertRule"}, {"preview", "PreviewAlertRule"}, {"instances", "ListAlertInstances"}}},
		{"incidents", [][2]string{{"list", "ListIncidents"}, {"summary", "GetIncidentSummary"}, {"get", "GetIncident"}, {"update", "UpdateIncident"}}},
		{"destinations", [][2]string{{"list", "ListAlertDestinations"}, {"candidates", "ListAlertDestinationCandidates"}, {"save", "SaveAlertDestination"}, {"delete", "DeleteAlertDestination"}, {"request-verification", "RequestDestinationVerification"}, {"verify", "VerifyAlertDestination"}, {"test", "TestAlertDestination"}, {"test-status", "GetDestinationTest"}}},
	} {
		sub := &cobra.Command{Use: group.name, Short: "Manage monitoring " + group.name}
		for _, method := range group.methods {
			write := !strings.HasPrefix(method[1], "List") && !strings.HasPrefix(method[1], "Get") && method[0] != "preview"
			sub.AddCommand(observabilityRPC(opts, method[0], "aes.monitoring.v1.AlertService", method[1], write, false))
		}
		cmd.AddCommand(sub)
	}
	return cmd
}

func observabilityRPC(opts *rootOptions, use, service, method string, write, secret bool) *cobra.Command {
	var file, secretFile, nameFlag, vmFlag, dcFlag, vpcFlag string
	cmd := &cobra.Command{Use: use, Short: method + " (public JSON request)", Long: method + " accepts the SDK protobuf JSON request via --file PATH or --file - (stdin). Existing resources use names from list responses. --project fills a missing top-level project_name. Preserve request_id, resource ID and expected_version on retries. Unknown fields are rejected. No mutation is retried automatically.", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if write && file == "" {
			return errors.New("--file is required for a mutation; use a reviewed JSON request with stable retry IDs")
		}
		if secret && secretFile == "" {
			return errors.New("--secret-file is required; secrets are never printed to the terminal")
		}
		cc, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		md, err := findMethod(service, method)
		if err != nil {
			return err
		}
		input := dynamicpb.NewMessage(md.Input())
		if file != "" {
			var r io.Reader = cmd.InOrStdin()
			if file != "-" {
				f, err := os.Open(file)
				if err != nil {
					return err
				}
				defer f.Close()
				r = f
			}
			raw, err := io.ReadAll(io.LimitReader(r, (1<<20)+1))
			if err != nil {
				return err
			}
			if len(raw) > 1<<20 {
				return errors.New("request exceeds 1 MiB")
			}
			if err := protojson.Unmarshal(raw, input); err != nil {
				return errors.New("invalid request JSON; check field names and types against the SDK contract")
			}
		}
		// Convenience flags fill missing top-level fields; a --file value wins.
		for _, fill := range []struct{ field, value string }{
			{"project_name", cc.profile.Project},
			{"datacenter_name", datacenterDefault(dcFlag, cc.profile.Region, write)},
			{"name", nameFlag},
			{"target_vm", vmFlag},
			{"vpc_name", vpcFlag},
		} {
			if fd := md.Input().Fields().ByName(protoreflect.Name(fill.field)); fd != nil && fd.Kind() == protoreflect.StringKind && input.Get(fd).String() == "" && fill.value != "" {
				input.Set(fd, protoreflect.ValueOfString(fill.value))
			}
		}
		// Mutations are idempotent by request_id. Generate one when the request
		// omits it, and show it so a retry can reuse the exact same request.
		if fd := md.Input().Fields().ByName("request_id"); write && fd != nil && fd.Kind() == protoreflect.StringKind && input.Get(fd).String() == "" {
			id := newRequestID()
			input.Set(fd, protoreflect.ValueOfString(id))
			fmt.Fprintf(cmd.ErrOrStderr(), "request_id %s (add \"request_id\": \"%s\" to the request to retry it).\n", id, id)
		}
		var outFile *os.File
		if secret {
			outFile, err = os.OpenFile(secretFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
			if err != nil {
				return fmt.Errorf("create secret file without overwriting: %w", err)
			}
			defer outFile.Close()
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
		defer cancel()
		output, err := callObservability(ctx, cc, md, input, write)
		if err != nil {
			if outFile != nil {
				_ = outFile.Close()
				if removeErr := os.Remove(secretFile); removeErr != nil {
					fmt.Fprintln(cmd.ErrOrStderr(), "Empty secret file could not be removed; inspect it before retrying.")
				}
			}
			return err
		}
		if outFile != nil {
			field := output.Descriptor().Fields().ByName("secret")
			value := output.Get(field).String()
			output.Clear(field)
			if value == "" {
				_ = outFile.Close()
				if err := os.Remove(secretFile); err != nil {
					return err
				}
				if err := outputfmt.Write(cmd.OutOrStdout(), cc.profile.Format, output); err != nil {
					return err
				}
				return errors.New("the request already completed but its one-time secret is unavailable; inspect the returned resource and revoke the credential or rotate the webhook with zero overlap before creating another")
			}
			if _, err := io.WriteString(outFile, value+"\n"); err != nil {
				_ = outputfmt.Write(cmd.OutOrStdout(), cc.profile.Format, output)
				return fmt.Errorf("credential created but saving its secret failed; revoke the credential: %w", err)
			}
			if err := outFile.Sync(); err != nil {
				_ = outputfmt.Write(cmd.OutOrStdout(), cc.profile.Format, output)
				return fmt.Errorf("credential created but secret file sync failed: %w", err)
			}
			fmt.Fprintln(cmd.ErrOrStderr(), "Secret saved to the requested private file. Keep it out of source control and CI artifacts.")
		}
		if write && opts.wait {
			result, err := cc.maybeWait(output)
			if err != nil {
				return err
			}
			return outputfmt.Write(cmd.OutOrStdout(), cc.profile.Format, result)
		}
		return outputfmt.Write(cmd.OutOrStdout(), cc.profile.Format, output)
	}}
	cmd.Flags().StringVarP(&file, "file", "f", "", "protobuf JSON request file, or - for stdin")
	if in := requestFields(service, method); in != nil {
		if in.ByName("name") != nil {
			cmd.Flags().StringVar(&nameFlag, "name", "", "resource name (fills the request's name)")
		}
		if in.ByName("target_vm") != nil {
			cmd.Flags().StringVar(&vmFlag, "vm", "", "VM resource name (fills target_vm)")
		}
		if in.ByName("vpc_name") != nil {
			cmd.Flags().StringVar(&vpcFlag, "vpc", "", "VPC resource name (fills vpc_name)")
		}
		if in.ByName("datacenter_name") != nil {
			cmd.Flags().StringVar(&dcFlag, "datacenter", "", "datacenter (defaults to the profile region)")
		}
	}
	cmd.Annotations = map[string]string{"rpc-service": service, "rpc-method": method}
	if secret {
		cmd.Flags().StringVar(&secretFile, "secret-file", "", "new private output file for the one-time secret (never overwritten)")
	}
	return cmd
}

// callObservability sends one unary request. write marks a mutation, whose
// outcome is unconfirmed when the request was sent but its response could not
// be read or decoded.
func callObservability(ctx context.Context, cc *commandContext, method protoreflect.MethodDescriptor, input *dynamicpb.Message, write bool) (*dynamicpb.Message, error) {
	cfg, err := cc.sdkConfig()
	if err != nil {
		return nil, err
	}
	raw, err := protojson.Marshal(input)
	if err != nil {
		return nil, err
	}
	service := method.Parent().(protoreflect.ServiceDescriptor)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.BaseURL()+"/"+string(service.FullName())+"/"+string(method.Name()), bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	client := *cfg.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("request failed; for a mutation, retry the exact request ID before starting another")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
	if err != nil {
		if write {
			return nil, errors.New("response interrupted; mutation status is unconfirmed")
		}
		return nil, fmt.Errorf("response interrupted: %w", err)
	}
	if len(body) > 4<<20 {
		return nil, errors.New("response exceeds 4 MiB; narrow the query or page size")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, connectErrorFromJSON(resp.StatusCode, body)
	}
	out := dynamicpb.NewMessage(method.Output())
	if err := decodeResponse(body, out); err != nil {
		if write {
			return nil, fmt.Errorf("could not decode the server response; mutation status is unconfirmed, retry the same request_id: %w", err)
		}
		return nil, fmt.Errorf("could not decode the server response: %w", err)
	}
	return out, nil
}

// responseUnmarshal decodes server responses. Fields newer than this build's
// descriptors are ignored, so additive API changes do not break the CLI.
// Requests the user supplies stay strict.
var responseUnmarshal = protojson.UnmarshalOptions{DiscardUnknown: true}

func decodeResponse(body []byte, out proto.Message) error {
	return responseUnmarshal.Unmarshal(body, out)
}

// requestFields returns the input message fields of service/method, or nil when
// the descriptor is not registered.
func requestFields(service, method string) protoreflect.FieldDescriptors {
	md, err := findMethod(service, method)
	if err != nil {
		return nil
	}
	return md.Input().Fields()
}

// datacenterDefault: an explicit --datacenter always applies; the profile
// region fills only mutations, so a list is never silently narrowed to one DC.
func datacenterDefault(flag, profile string, write bool) string {
	if flag != "" || !write {
		return flag
	}
	return profile
}
