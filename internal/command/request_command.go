package command

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/AES-Services/metalhost-cli/internal/output"
	monitoringv1 "github.com/AES-Services/metalhost-sdk/gen/go/metalhost/monitoring/v1"
)

// oneRequest is one run of a command that sends one API request.
type oneRequest struct {
	cmd   *cobra.Command
	cc    *commandContext
	input *dynamicpb.Message
	// given are the request's fields that the person set, in the file or with a flag.
	given map[string]bool
	// inFile are those of them that the file has.
	inFile map[string]bool
	// id is the field with the ID of the request, or "" when it has none. madeID says that the person
	// left the ID out and this program chose it.
	id     string
	madeID bool
	flags  []*requestFlag
	// argument is the field that the word after the command stands for.
	argument string
}

func (r *oneRequest) text(field string) string { return stringSubField(r.input, field) }

// set fills a field that the person left out.
func (r *oneRequest) set(field string, v protoreflect.Value) {
	fd := r.input.Descriptor().Fields().ByName(protoreflect.Name(field))
	if fd == nil || r.given[field] || !v.IsValid() {
		return
	}
	r.input.Set(fd, v)
}

func (r *oneRequest) setText(field, value string) { r.set(field, protoreflect.ValueOfString(value)) }

// observabilityRPC is the command of one API request. Every field that fits in a flag has one, and
// --file takes the request as JSON. What the request needs and the person did not say is filled in:
// the scope from the profile, versions and settings that stay as they are from the resource itself.
func observabilityRPC(opts *rootOptions, use, service, method string, write, secret bool) *cobra.Command {
	md, err := findMethod(service, method)
	if err != nil {
		panic(err) // a wrong name in this program, which every test of the command tree finds
	}
	info := requestInfos[method]
	fields := md.Input().Fields()
	argument := info.argument
	if argument == "" && fields.ByName("name") != nil && !strings.HasPrefix(method, "Create") {
		argument = "name"
	}
	var (
		file, secretFile string
		yes              bool
		pages            pageFlags
		flags            []*requestFlag
	)
	paged := fields.ByName("page_token") != nil
	cmd := &cobra.Command{Use: use, Short: info.short, Example: examples(info.example), Args: cobra.NoArgs}
	if cmd.Short == "" {
		cmd.Short = method
	}
	if argument != "" {
		cmd.Use += " [" + argumentTitle(argument) + "]"
		cmd.Args = cobra.MaximumNArgs(1)
	}
	cmd.Long = cmd.Short + "."
	if info.long != "" {
		cmd.Long += "\n\n" + info.long
	}
	cmd.Long += "\n\n--file takes the request as JSON, and - reads it from stdin:\n" + requestTemplate(md.Input(), "", 2)
	cmd.Annotations = map[string]string{"rpc-service": service, "rpc-method": method, "rpc-argument": argument}

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if secret && secretFile == "" {
			return refuse("--secret-file is required: the secret is written to that file, never to the terminal")
		}
		cc, err := loadCommandContext(opts)
		if err != nil {
			return err
		}
		r := &oneRequest{cmd: cmd, cc: cc, input: dynamicpb.NewMessage(md.Input()), given: map[string]bool{}, inFile: map[string]bool{}, flags: flags, argument: argument}
		if file != "" {
			raw, err := readRequest(cmd, file)
			if err != nil {
				return err
			}
			if r.inFile, err = decodeRequest(raw, r.input); err != nil {
				return err
			}
			maps.Copy(r.given, r.inFile)
		}
		if len(args) == 1 {
			// The argument is the flag of that field, given without its name.
			if err := setArgument(cmd, flags, argument, args[0]); err != nil {
				return err
			}
		}
		if err := fillFromFlags(cmd, r.input, flags, r.inFile); err != nil {
			return err
		}
		for _, f := range flags {
			if field := string(f.field.Name()); cmd.Flags().Changed(f.name) && !leftOut(r.input, field) {
				r.given[field] = true
			}
		}
		if write && file == "" && len(r.given) == 0 {
			return refuse("say what to do with flags, or give the request as JSON with --file. `metalhost %s --help` shows both", commandKey(cmd))
		}
		if err := r.fillScope(write); err != nil {
			return err
		}
		if paged {
			r.fillPages(pages)
		}
		for _, field := range info.required {
			if !r.given[field] && !r.input.Has(fields.ByName(protoreflect.Name(field))) {
				return refuse("--%s is required", flagNameOf(fields.ByName(protoreflect.Name(field))))
			}
		}
		if argument != "" && r.text(argument) == "" && !info.optionalArgument {
			return refuse("say which one: metalhost %s %s", commandKey(cmd), argumentTitle(argument))
		}
		if write {
			r.identify()
		}
		if info.prepare != nil {
			if err := info.prepare(r); err != nil {
				return err
			}
		}
		if info.ask != nil {
			notice, question := info.ask(r)
			if err := askAtTerminal(cmd, yes, notice, question); err != nil {
				return err
			}
		}
		if write {
			return r.change(md, secretFile)
		}
		return r.read(md, pages.all)
	}

	cmd.Flags().StringVarP(&file, "file", "f", "", "the request as JSON, or - for stdin")
	flags = addRequestFlags(cmd, md)
	for name, help := range info.help {
		if f := cmd.Flags().Lookup(name); f != nil {
			f.Usage = help
		}
	}
	if paged {
		addPageFlags(cmd, &pages)
	}
	if secret {
		cmd.Flags().StringVar(&secretFile, "secret-file", "", "new private file for the one-time secret (never overwritten)")
	}
	if info.ask != nil {
		cmd.Flags().BoolVar(&yes, "yes", false, "skip the question")
	}
	return cmd
}

func argumentTitle(field string) string {
	switch field {
	case "target_vm":
		return "VM"
	case "quota_key":
		return "QUOTA"
	case "security_group":
		return "SECURITY-GROUP"
	case "totp_code":
		return "CODE"
	}
	return strings.ToUpper(strings.TrimSuffix(field, "_name"))
}

func setArgument(cmd *cobra.Command, flags []*requestFlag, field, value string) error {
	for _, f := range flags {
		if string(f.field.Name()) != field {
			continue
		}
		if cmd.Flags().Changed(f.name) && f.text != value {
			return refuse("--%s says something else than %q; give it once", f.name, value)
		}
		return cmd.Flags().Set(f.name, value)
	}
	return fmt.Errorf("the request has no field %q", field)
}

func readRequest(cmd *cobra.Command, file string) ([]byte, error) {
	r := cmd.InOrStdin()
	if file != "-" {
		f, err := os.Open(file)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		r = f
	}
	raw, err := io.ReadAll(io.LimitReader(r, (1<<20)+1))
	if err != nil {
		return nil, fmt.Errorf("read the request: %w", err)
	}
	if len(raw) > 1<<20 {
		return nil, refuse("the request is larger than 1 MiB")
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil, refuse("the request is empty")
	}
	return raw, nil
}

// fillScope fills in where the request applies: the project, organization and billing account in
// use, and for a change the datacenter. A list covers all datacenters unless --region narrows it.
func (r *oneRequest) fillScope(write bool) error {
	global := r.cmd.Flags()
	if project := r.text("project_name"); project != "" && !global.Changed("project") {
		r.cc.profile.Project = project // the file can name another project than the one in use
	}
	org := qualifyName(r.cc.profile.Organization, "organizations/")
	for _, scope := range []struct{ field, value, flag string }{
		{"project_name", r.cc.profile.Project, "project"},
		{"organization_name", org, "org"},
	} {
		if err := fillScope(r.input, scope.field, scope.value, scope.flag, global.Changed(scope.flag), r.given[scope.field]); err != nil {
			return err
		}
	}
	if fd := r.input.Descriptor().Fields().ByName("datacenter_name"); fd != nil && r.text("datacenter_name") == "" && (write || global.Changed("region")) {
		r.setText("datacenter_name", r.cc.profile.Region)
	}
	if fd := r.input.Descriptor().Fields().ByName("billing_account_name"); fd != nil && r.text("billing_account_name") == "" {
		account, err := billingAccountOr(r.cmd, r.cc, "")
		if err != nil {
			return err
		}
		r.setText("billing_account_name", account)
	}
	if fd := r.input.Descriptor().Fields().ByName("project_name"); fd != nil && r.text("project_name") == "" {
		if _, err := requireProject(r.cc, ""); err != nil {
			return err
		}
	}
	return nil
}

func (r *oneRequest) fillPages(pages pageFlags) {
	if fd := r.input.Descriptor().Fields().ByName("page_size"); fd != nil && (!r.given["page_size"] || r.cmd.Flags().Changed("page-size") || r.cmd.Flags().Changed("limit")) {
		r.input.Set(fd, protoreflect.ValueOfInt32(effectivePageSize(pages)))
	}
	if pages.pageToken != "" {
		setPageToken(r.input, pages.pageToken)
	}
}

func (r *oneRequest) read(md protoreflect.MethodDescriptor, all bool) error {
	first, err := r.cc.dynamicCall(r.cmd.Context(), md, r.input)
	if err != nil {
		return err
	}
	if all || filtersRegion(r.cmd) {
		for token := nextPageToken(first); token != ""; {
			setPageToken(r.input, token)
			next, err := r.cc.dynamicCall(r.cmd.Context(), md, r.input)
			if err != nil {
				return err
			}
			appendListItems(first, next)
			if nextPageToken(next) == token {
				break
			}
			token = nextPageToken(next)
		}
		clearNextPageToken(first)
	}
	narrowToRegion(r.cmd, r.cc, first)
	if md.Name() == "GetVmNetworkInterfaces" {
		return writeRPCResult(r.cmd.OutOrStdout(), r.cc, first)
	}
	if md.Name() == "QueryVMMonitoring" && r.cc.tableFormat() {
		return r.writeMeasurements(first)
	}
	return r.cc.write(first)
}

// change sends a request that changes something. A request with an ID can be sent again without
// doing it twice, so the ID is said before the request leaves.
func (r *oneRequest) change(md protoreflect.MethodDescriptor, secretFile string) error {
	retry := r.retryCommand()
	var secret *os.File
	if secretFile != "" {
		var err error
		if secret, err = os.OpenFile(secretFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err != nil {
			return fmt.Errorf("create the file for the secret: %w", err)
		}
		defer secret.Close()
	}
	answer, err := r.cc.dynamicCall(r.cmd.Context(), md, r.input)
	if err != nil {
		if secret != nil {
			_ = secret.Close()
			if removeErr := os.Remove(secretFile); removeErr != nil {
				fmt.Fprintf(r.cmd.ErrOrStderr(), "The empty file %s could not be removed: %v\n", secretFile, removeErr)
			}
		}
		if !outcomeUnknown(err) {
			return err
		}
		next := "Look whether it was made before you run the command again."
		if retry != "" {
			next = "Run this" + r.sameInput() + ". It is not done twice:\n  " + retry
		}
		return &exitError{code: exitUnavailable, cause: err, message: fmt.Sprintf("we do not know whether the change was made (%s).\n%s", errorText(err), next)}
	}
	if secret != nil {
		if err := r.saveSecret(answer.ProtoReflect(), secret, secretFile); err != nil {
			return errors.Join(output.Write(r.cmd.OutOrStdout(), r.cc.profile.Format, answer), err)
		}
	}
	if kind := nameKinds[argumentKindOf(r.cmd)]; kind.title != "" && strings.HasPrefix(string(md.Name()), "Delete") {
		return writeDeleted(r.cmd, r.cc, kind.title, r.text(r.argument), answer)
	}
	if fd := answer.ProtoReflect().Descriptor().Fields().ByName("recovery_codes"); fd != nil {
		// They are shown once, so -q must not leave them out.
		var codes []string
		for i, list := 0, answer.ProtoReflect().Get(fd).List(); i < list.Len(); i++ {
			codes = append(codes, list.Get(i).String())
		}
		return writeSecret(r.cc, answer, codes...)
	}
	return r.cc.write(answer)
}

// identify gives the request an ID when it takes one and has none.
func (r *oneRequest) identify() {
	for _, field := range []string{"request_id", "idempotency_key"} {
		fd := r.field(field)
		if fd == nil || fd.Kind() != protoreflect.StringKind {
			continue
		}
		r.id, r.madeID = field, r.text(field) == ""
		switch text := r.text(field); {
		case r.madeID:
			r.input.Set(fd, protoreflect.ValueOfString(newRequestID()))
		case uuidPattern.MatchString(text): // the API takes no capitals, which some programs make
			r.input.Set(fd, protoreflect.ValueOfString(strings.ToLower(text)))
		}
		return
	}
}

// sameInput says what else the command of a retry needs.
func (r *oneRequest) sameInput() string {
	if f := r.cmd.Flags().Lookup("file"); f != nil && f.Value.String() == "-" {
		return ", with the same input"
	}
	return ""
}

// retryCommand is the command that sends exactly the same request again. Names are written out in
// full, and so is what was read from the resource: after the change, both can be something else. It
// also names the project, because the same ID in another project is another request. It is empty when
// the request takes no ID.
func (r *oneRequest) retryCommand() string {
	if r.id == "" {
		return ""
	}
	say := r.madeID
	words := []string{r.cmd.CommandPath()}
	if r.argument != "" && !r.inFile[r.argument] {
		words = append(words, shellWord(r.text(r.argument)))
	}
	own := map[string]bool{}
	for _, f := range r.flags {
		own[f.name] = true
		field := string(f.field.Name())
		if field == r.argument || !r.input.Has(f.field) && !r.cmd.Flags().Changed(f.name) {
			continue
		}
		if r.inFile[field] && field != "lease_id" { // that one may have been an address, see vmInterface
			continue
		}
		if strings.HasPrefix(field, "expected_") && !r.given[field] {
			say = true
		}
		words = append(words, f.words(r.input)...)
	}
	for _, scope := range r.scope() {
		if flag, value := scope[0], scope[1]; !own[flag] && value != "" {
			own[flag] = true
			words = append(words, "--"+flag, shellWord(value))
		}
	}
	r.cmd.InheritedFlags() // makes the program's own flags known to a command that another one runs
	r.cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if f.Changed && !own[f.Name] {
			words = append(words, flagWords(f)...)
		}
	})
	command := strings.Join(words, " ")
	if say {
		fmt.Fprintf(r.cmd.ErrOrStderr(), "Request ID %s. To send this same request again%s:\n  %s\n", r.text(r.id), r.sameInput(), command)
	}
	return command
}

// scope pairs the flags for the project and the organization with those of the request, where the
// file does not say them.
func (r *oneRequest) scope() (scope [][2]string) {
	if !r.inFile["project_name"] {
		scope = append(scope, [2]string{"project", r.text("project_name")})
	}
	if fd := r.field("destination"); fd != nil && fd.Message() != nil && !fd.IsList() {
		scope = append(scope, [2]string{"project", stringSubField(r.input.Get(fd).Message(), "project_name")})
	}
	if !r.inFile["organization_name"] {
		scope = append(scope, [2]string{"org", r.text("organization_name")})
	}
	return scope
}

// saveSecret moves the one-time secret from the answer into the file.
func (r *oneRequest) saveSecret(answer protoreflect.Message, file *os.File, path string) error {
	fd := answer.Descriptor().Fields().ByName("secret")
	if fd == nil {
		return errors.New("the answer has no secret")
	}
	secret := answer.Get(fd).String()
	answer.Clear(fd)
	if secret == "" {
		_ = file.Close()
		if err := os.Remove(path); err != nil {
			return err
		}
		return errors.New("this request was already done, and its secret is shown only once. Revoke the credential, or rotate the webhook's secret again without an overlap, and then create a new one")
	}
	if _, err := io.WriteString(file, secret+"\n"); err != nil {
		return fmt.Errorf("the secret was made but could not be saved; revoke it and make another: %w", err)
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("the secret was made but it is not certain that it was saved; check %s: %w", path, err)
	}
	fmt.Fprintf(r.cmd.ErrOrStderr(), "The secret is in %s. It is not shown again.\n", path)
	return nil
}

// writeMeasurements sums up each series in one line, as "vm metrics" does.
func (r *oneRequest) writeMeasurements(answer proto.Message) error {
	raw, err := proto.Marshal(answer)
	if err != nil {
		return err
	}
	var resp monitoringv1.QueryVMMonitoringResponse
	if err := proto.Unmarshal(raw, &resp); err != nil {
		return err
	}
	var rows [][]string
	measured := map[string]bool{}
	for _, series := range resp.GetSeries() {
		measured[series.GetMetricId()] = true
		rows = append(rows, append([]string{series.GetMetricId(), seriesText(series.GetDimensions())}, sampleCells(series.GetSamples(), 0)...))
	}
	for _, quality := range resp.GetQuality() {
		if len(rows) > 0 && !measured[quality.GetMetricId()] {
			fmt.Fprintf(r.cmd.ErrOrStderr(), "No measurements of %s: %s.\n", quality.GetMetricId(), strings.ToLower(strings.ReplaceAll(quality.GetStatus(), "_", " ")))
		}
	}
	return r.cc.writeRows(answer, []string{"METRIC", "OF", "LATEST", "MIN", "AVERAGE", "MAX", "SAMPLES", "LAST_SAMPLE(UTC)"}, rows)
}
