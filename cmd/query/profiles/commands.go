package profiles

import (
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/flanksource/clicky"
	"github.com/flanksource/clicky/entity"
	"github.com/flanksource/clicky/flags"
	"github.com/flanksource/commons-db/query"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const (
	commandGroupBuiltin  = "commands"
	commandGroupProfiles = "profiles"
)

// ExposeOptions configures ExposeCommands.
type ExposeOptions struct {
	// Reserved are root command names the tree does not hold yet but will
	// answer to — cobra adds help and completion at Execute, and some commands
	// join the tree only in some modes. A profile never takes one of them, so
	// its command name is the same in --help as when it runs.
	Reserved []string
}

// ExposeCommands puts every runnable registered profile at the CLI root as
// `query <slug>`, beside the built-in commands, so `query --help` lists them.
//
// The root command is `query profiles run <name>` with typed inputs: the run's
// paging flags (--limit, --offset, --cursor, --all, --sort, --order) plus one
// flag per declared param (`--<name>`) and per filter (`--filter.<column>` for a
// column, the request key HTTP uses), each with help drawn from the profile. So
// it pages, resumes and exports — `--all --format csv=out.csv` — by the same
// rules as the HTTP export. It is local-only: the run action and the entity
// command already are the profile's routes and chat tools.
//
// A profile that cannot be listed — a trace or top profile, one whose provider
// is retired or not runnable — gets no command: it could only fail.
//
// A slug a built-in already answers to takes a -profile suffix, and a numeric
// one after that if even that is taken. Two profiles cannot share a slug —
// RegisterDynamic registers one per slug — so only built-ins force a suffix.
func (s *Service) ExposeCommands(root *cobra.Command, options ExposeOptions) error {
	s.mu.Lock()
	profiles := make([]query.Profile, 0, len(s.registered))
	for _, profile := range s.registered {
		profiles = append(profiles, profile)
	}
	s.mu.Unlock()
	sort.Slice(profiles, func(i, j int) bool { return slugify(profiles[i].Name) < slugify(profiles[j].Name) })

	taken := map[string]bool{}
	for _, name := range options.Reserved {
		taken[name] = true
	}
	for _, command := range root.Commands() {
		taken[command.Name()] = true
		for _, alias := range command.Aliases {
			taken[alias] = true
		}
	}

	root.AddGroup(
		&cobra.Group{ID: commandGroupBuiltin, Title: "Commands:"},
		&cobra.Group{ID: commandGroupProfiles, Title: "Profiles:"},
	)
	for _, command := range root.Commands() {
		if command.GroupID == "" {
			command.GroupID = commandGroupBuiltin
		}
	}
	root.SetHelpCommandGroupID(commandGroupBuiltin)
	root.SetCompletionCommandGroupID(commandGroupBuiltin)

	for _, profile := range profiles {
		runs, err := advertisesRun(profile)
		if err != nil {
			return fmt.Errorf("profile %q: %w", profile.Name, err)
		}
		if !runs {
			continue
		}
		name := profileCommandName(slugify(profile.Name), taken)
		taken[name] = true
		command, err := s.profileCommand(profile, name, root.PersistentFlags())
		if err != nil {
			return fmt.Errorf("profile %q: %w", profile.Name, err)
		}
		root.AddCommand(command)
	}
	return nil
}

// profileCommandName is slug, or the first of slug-profile, slug-profile-2, …
// that nothing has taken.
func profileCommandName(slug string, taken map[string]bool) string {
	if !taken[slug] {
		return slug
	}
	name := slug + "-profile"
	for n := 2; taken[name]; n++ {
		name = fmt.Sprintf("%s-profile-%d", slug, n)
	}
	return name
}

// runPagingFlags are the RunFlags the profile command binds as they are; its
// --param and --filter are replaced by one typed flag per param and filter.
var runPagingFlags = map[string]bool{
	"limit": true, "offset": true, "cursor": true, "all": true, "sort": true, "order": true, "connection": true,
}

// profileCommand is one profile as a root command: `profiles run <name>`, with
// the run's paging flags and one flag per param and filter. An input whose name
// a global or paging flag already holds is renamed param.<key>; the run still
// receives the key the profile declared.
func (s *Service) profileCommand(profile query.Profile, use string, global *pflag.FlagSet) (*cobra.Command, error) {
	inputs, err := profileInputs(profile)
	if err != nil {
		return nil, err
	}
	command := &cobra.Command{
		Use:     use,
		Short:   fmt.Sprintf("Run the %s profile (%s)", profile.Name, profile.Provider.Type),
		GroupID: commandGroupProfiles,
		Args:    cobra.NoArgs,
	}
	fields, err := flags.ParseStructFields(reflect.TypeOf(RunFlags{}))
	if err != nil {
		return nil, err
	}
	for _, field := range fields {
		if runPagingFlags[field.FlagName] {
			flags.BindFlag(command, field)
		}
	}
	keys := make(map[string]string, len(inputs))
	for _, input := range inputs {
		flag := input.key
		if global.Lookup(flag) != nil || command.Flags().Lookup(flag) != nil || flag == "help" || flag == "version" {
			flag = "param." + input.key
		}
		keys[flag] = input.key
		command.Flags().String(flag, input.defaultValue, input.help)
		if input.required {
			if err := command.MarkFlagRequired(flag); err != nil {
				return nil, err
			}
		}
		if options := input.options; len(options) > 0 {
			if err := command.RegisterFlagCompletionFunc(flag, cobra.FixedCompletions(options, cobra.ShellCompDirectiveNoFileComp)); err != nil {
				return nil, err
			}
		}
	}
	command.RunE = func(c *cobra.Command, _ []string) error {
		// Flags parsed, so a failure from here on is the read's, not the
		// invocation's: the usage block would bury the reason.
		c.SilenceUsage = true
		paging := map[string]string{}
		var params, filters []string
		c.Flags().Visit(func(flag *pflag.Flag) {
			key, input := keys[flag.Name]
			switch {
			case runPagingFlags[flag.Name]:
				paging[flag.Name] = flag.Value.String()
			case !input:
			case strings.HasPrefix(key, query.ColumnFilterPrefix):
				filters = append(filters, strings.TrimPrefix(key, query.ColumnFilterPrefix)+"="+flag.Value.String())
			default:
				params = append(params, key+"="+flag.Value.String())
			}
		})
		options, err := decodeActionFlags[RunFlags](paging)
		if err != nil {
			return err
		}
		options.Params, options.Filters = params, filters
		required, err := requiresCallerConnection(s.context().Wrap(c.Context()), profile)
		if err != nil {
			return err
		}
		if options.Connection == "" && required && interactiveTerminal() {
			if options.Connection, err = s.promptConnection(c.Context(), profile); err != nil {
				return err
			}
			// The choice is echoed as the flag that makes it, so the same run can be
			// repeated where nobody is at a terminal to answer.
			fmt.Fprintf(c.ErrOrStderr(), "using --connection %q\n", options.Connection)
		}
		result, err := s.Run(entity.ContextWithOperationSurface(c.Context(), "cli"), profile.Name, options)
		if err != nil {
			return err
		}
		return entity.RenderResult(c.Context(), result)
	}
	clicky.MarkLocalOnly(command)
	return command, nil
}

// profileInput is one value a profile run accepts: a declared param or a
// server-side filter, keyed as the request carries it.
type profileInput struct {
	key          string
	defaultValue string
	help         string
	required     bool
	options      []string
}

// profileInputs lists a profile's params, then the filters no param already
// declares — a bound list param is both, and is offered once.
func profileInputs(profile query.Profile) ([]profileInput, error) {
	bindings, err := profile.FilterBindings()
	if err != nil {
		return nil, err
	}
	inputs := make([]profileInput, 0, len(profile.Params)+len(bindings))
	declared := make(map[string]bool, len(profile.Params))
	for _, param := range profile.Params {
		declared[param.Name] = true
		if param.Hidden {
			continue
		}
		inputs = append(inputs, profileInput{
			key: param.Name, defaultValue: paramDefault(param.Default), help: paramHelp(param),
			required: param.Required && param.Default == nil, options: param.Options,
		})
	}
	for _, binding := range bindings {
		if declared[binding.Key] {
			continue
		}
		declared[binding.Key] = true
		inputs = append(inputs, profileInput{key: binding.Key, help: filterHelp(binding), options: binding.Options})
	}
	return inputs, nil
}

func paramHelp(param query.ParamDef) string {
	help := param.Description
	if help == "" {
		help = param.DisplayLabel()
	}
	var notes []string
	switch param.Type {
	case "", query.ParamTypeString:
	case query.ParamTypeList, query.ParamTypeLabels:
		notes = append(notes, "comma-separated")
		if param.Field != "" {
			notes = append(notes, "prefix ! to exclude")
		}
	default:
		notes = append(notes, string(param.Type))
	}
	if len(param.Options) > 0 {
		notes = append(notes, "one of: "+strings.Join(param.Options, ", "))
	}
	if param.Required && param.Default == nil {
		notes = append(notes, "required")
	}
	return withNotes(help, notes)
}

func filterHelp(binding query.ColumnFilterBinding) string {
	var notes []string
	switch binding.ControlType() {
	case "multi-filter", "value", "labels", "workload":
		if binding.Multi {
			notes = append(notes, "comma-separated")
		}
		notes = append(notes, "prefix ! to exclude")
	case "number", "duration", "date-range", "day-range":
		notes = append(notes, "bounds as >=from,<to")
	}
	if binding.Unit != "" {
		notes = append(notes, "in "+binding.Unit)
	}
	if len(binding.Options) > 0 {
		notes = append(notes, "one of: "+strings.Join(binding.Options, ", "))
	}
	label := binding.Label
	if label == "" {
		label = binding.Key
	}
	return withNotes("Filter by "+label, notes)
}

func withNotes(help string, notes []string) string {
	if len(notes) == 0 {
		return help
	}
	return help + " (" + strings.Join(notes, "; ") + ")"
}

// paramDefault renders a declared default as the flag shows it; a list joins
// with the commas the flag accepts.
func paramDefault(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case []string:
		return strings.Join(v, ",")
	case []any:
		items := make([]string, len(v))
		for i, item := range v {
			items[i] = fmt.Sprint(item)
		}
		return strings.Join(items, ",")
	default:
		return fmt.Sprint(v)
	}
}
