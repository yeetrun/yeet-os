// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"strings"

	"github.com/shayne/yargs/v2"
	"github.com/yeetrun/yeet/pkg/buildinfo"
	"github.com/yeetrun/yeet/pkg/cli"
	"github.com/yeetrun/yeet/pkg/yeet"
	"golang.org/x/term"
)

var (
	bridgedArgs                   []string
	handleHostCleanupFn           = yeet.HandleHostCleanup
	handleHostSetFn               = yeet.HandleHostSet
	handleSvcCmdFn                = yeet.HandleSvcCmd
	handleUpgradeFn               = yeet.HandleUpgrade
	handleVMSSHProxyFn            = yeet.HandleVMSSHProxy
	isTerminalFn                  = term.IsTerminal
	maybePrintUpdateAdvisoryFn    = yeet.MaybePrintUpdateAdvisory
	projectHostCountForAdvisoryFn = yeet.ProjectHostCountForAdvisory
	rawArgs                       []string
)

func main() {
	os.Exit(run())
}

func run() int {
	// Keep buildinfo linked into yeet so release ldflags can stamp the binary.
	_ = buildinfo.Version()
	rawArgs = os.Args[1:]
	if len(rawArgs) > 0 && rawArgs[0] == "__complete" {
		for _, candidate := range completeWords(rawArgs[1:], localServiceNames) {
			fmt.Println(candidate)
		}
		return 0
	}
	globalFlags, remaining, err := parseGlobalFlags(rawArgs)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := applyGlobalUIFlags(globalFlags); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	remaining = preserveConfigHostFlag(remaining, globalFlags)

	overrides := resolveGlobalOverrides(globalFlags)
	applyRuntimeOverrides(overrides)
	route := prepareCommandRoute(remaining, overrides.service)
	applyRuntimeOverrides(route.runtimeOverrides)
	bridgedArgs = route.bridgedArgs
	args := route.args

	helpConfig := buildHelpConfig()
	if handleSchemaBackedHelp(args, helpConfig) {
		return 0
	}

	handlers := make(map[string]yargs.SubcommandHandler)
	for _, name := range cli.RemoteCommandNames() {
		handlers[name] = handleRemote
	}
	handlers["tailscale"] = yeet.HandleTailscale
	handlers["mount"] = handleMountSys
	handlers["umount"] = handleMountSys
	handlers["init"] = yeet.HandleInit
	handlers["list-hosts"] = handleListHosts
	handlers["config"] = yeet.HandleConfig
	handlers["ssh"] = yeet.HandleSSH
	handlers["_vm-ssh-proxy"] = handleVMSSHProxyFn
	handlers["skirt"] = yeet.HandleSkirt
	handlers["upgrade"] = handleUpgradeFn

	groups := buildGroupHandlers()
	exitCode := 0
	if err := yargs.RunSubcommandsWithGroups(context.Background(), args, helpConfig, globalFlagsParsed{}, handlers, groups); err != nil {
		yeet.PrintCLIError(os.Stderr, err)
		exitCode = 1
	}
	printCommandUpdateAdvisory(args, exitCode)
	return exitCode
}

func printCommandUpdateAdvisory(args []string, exitCode int) {
	if len(args) > 0 && args[0] == "skill" {
		return
	}
	maybePrintUpdateAdvisoryFn(
		os.Stderr,
		args,
		exitCode,
		isTerminalFn(int(os.Stdout.Fd())),
		isTerminalFn(int(os.Stderr.Fd())),
		projectHostCountForAdvisoryFn(),
	)
}

func preserveConfigHostFlag(args []string, flags globalFlagsParsed) []string {
	host := strings.TrimSpace(flags.Host)
	if host == "" || len(args) == 0 || args[0] != "config" {
		return args
	}
	out := append([]string{}, args...)
	out = append(out, "--host", host)
	return out
}

func handleSchemaBackedHelp(args []string, config yargs.HelpConfig) bool {
	if len(args) == 0 {
		return false
	}
	if args[0] == "help" && len(args) > 1 {
		target := yargs.ApplyAliases(args[1:], config)
		return printSchemaBackedHelp(target, config)
	}
	if hasHumanHelpFlag(args) {
		return printSchemaBackedHelp(args, config)
	}
	return false
}

func printSchemaBackedHelp(args []string, config yargs.HelpConfig) bool {
	resolved, ok, err := yargs.ResolveCommandWithRegistry(args, cli.RemoteCommandRegistry())
	if err != nil || !ok || (resolved.FlagsSchema == nil && resolved.ArgsSchema == nil) {
		return false
	}
	switch len(resolved.Path) {
	case 1:
		flagsSchema := schemaOrEmpty(resolved.FlagsSchema)
		argsSchema := schemaOrEmpty(resolved.ArgsSchema)
		fmt.Print(yargs.GenerateSubCommandHelp(config, resolved.Path[0], globalFlagsParsed{}, flagsSchema, argsSchema))
	case 2:
		help := yargs.GenerateGroupCommandHelp(config, resolved.Path[0], resolved.Path[1], globalFlagsParsed{})
		fmt.Print(insertGroupCommandOptions(help, resolved.FlagsSchema))
	default:
		return false
	}
	return true
}

func insertGroupCommandOptions(help string, schema any) string {
	options := humanSchemaOptions(schema)
	if options == "" {
		return help
	}
	section := "OPTIONS:\n" + options +
		fmt.Sprintf("%-30s %s\n\n", "    -h, --help", "Show this help message")
	for _, marker := range []string{"GLOBAL OPTIONS:\n", "EXAMPLES:\n"} {
		if idx := strings.Index(help, marker); idx >= 0 {
			return help[:idx] + section + help[idx:]
		}
	}
	return help + section
}

func humanSchemaOptions(schema any) string {
	if schema == nil {
		return ""
	}
	typ := reflect.TypeOf(schema)
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct {
		return ""
	}

	var options strings.Builder
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if !field.IsExported() {
			continue
		}
		name := field.Tag.Get("flag")
		if name == "" {
			name = strings.ToLower(field.Name)
		}
		label := "--" + name + " " + field.Type.String()
		if short := field.Tag.Get("short"); short != "" {
			label = "-" + short + ", " + label
		}
		fmt.Fprintf(&options, "    %-25s %s\n", label, field.Tag.Get("help"))
	}
	return options.String()
}

func schemaOrEmpty(schema any) any {
	if schema != nil {
		return schema
	}
	return struct{}{}
}

func hasHumanHelpFlag(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		if arg == "--help" || arg == "-h" {
			return true
		}
	}
	return false
}

type runtimeOverrides struct {
	host    string
	service string
}

type commandRoute struct {
	runtimeOverrides
	args        []string
	bridgedArgs []string
}

func resolveGlobalOverrides(flags globalFlagsParsed) runtimeOverrides {
	overrides := runtimeOverrides{host: flags.Host}
	if flags.Service == "" {
		return overrides
	}
	service, host, ok := splitQualifiedName(flags.Service)
	if ok && host != "" {
		overrides.host = host
	}
	overrides.service = service
	return overrides
}

func prepareCommandRoute(remaining []string, service string) commandRoute {
	args := yargs.ApplyAliases(remaining, buildHelpConfig())
	args = rewriteEnvSetArgs(args)

	route := commandRoute{
		runtimeOverrides: runtimeOverrides{service: service},
		args:             args,
	}
	if host, updated, ok := splitCommandHost(args); ok {
		route.host = host
		route.args = updated
		if len(route.args) == 1 && route.args[0] == cli.CommandEvents {
			route.args = append(route.args, "--all")
		}
	}
	if len(route.args) <= 1 {
		return route
	}

	remoteSpecs := cli.RemoteFlagSpecs()
	groupSpecs := cli.RemoteGroupFlagSpecs()
	svc, host, bridged, ok := bridgeServiceArgs(route.args, remoteSpecs, groupSpecs, route.service)
	if !ok {
		return route
	}
	route.service = svc
	if host != "" {
		route.host = host
	}
	route.bridgedArgs = bridged
	route.args = bridged
	return route
}

func applyRuntimeOverrides(overrides runtimeOverrides) {
	if overrides.host != "" {
		yeet.SetHostOverride(overrides.host)
	}
	if overrides.service != "" {
		yeet.SetServiceOverride(overrides.service)
	}
}

func handleRemote(_ context.Context, args []string) error {
	if len(bridgedArgs) > 0 {
		return handleSvcCmdFn(bridgedArgs)
	}
	return handleSvcCmdFn(args)
}

func handleDockerGroup(ctx context.Context, args []string) error {
	full := append([]string{"docker"}, args...)
	return handleRemote(ctx, full)
}

func handleVMGroup(ctx context.Context, args []string) error {
	full := append([]string{"vm"}, args...)
	return handleRemote(ctx, full)
}

func handleEnvGroup(ctx context.Context, args []string) error {
	full := append([]string{"env"}, args...)
	return handleRemote(ctx, full)
}

func handleServiceGroup(ctx context.Context, args []string) error {
	full := append([]string{"service"}, args...)
	return handleRemote(ctx, full)
}

func handleSnapshotsGroup(ctx context.Context, args []string) error {
	full := append([]string{"snapshots"}, args...)
	yeet.SetServiceOverride(yeet.SystemServiceName())
	return handleRemote(ctx, full)
}

func handleMountSys(ctx context.Context, _ []string) error {
	return yeet.HandleMountSys(ctx, rawArgs)
}
