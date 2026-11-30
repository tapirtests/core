package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"

	"github.com/tapirtests/core/engine"
	"github.com/tapirtests/core/format"
	"github.com/tapirtests/core/protocol"
	httpdriver "github.com/tapirtests/core/protocol/http"
	"github.com/tapirtests/core/report"
)

const (
	exitPassed = 0
	exitFailed = 1
	exitError  = 2
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	usage := func(w io.Writer) {
		fmt.Fprintln(w, "Usage: tapir run [--report report.json] <tapir.json>")
	}
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		usage(stdout)
		return exitPassed
	}
	if len(args) == 0 || args[0] != "run" {
		usage(stderr)
		return exitError
	}

	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { usage(stderr) }
	reportPath := flags.String("report", "", "write a JSON report to a new file")
	if err := flags.Parse(args[1:]); err != nil {
		if err == flag.ErrHelp {
			return exitPassed
		}
		return exitError
	}
	if flags.NArg() != 1 {
		usage(stderr)
		return exitError
	}

	project, diagnostics, err := format.Load(flags.Arg(0))
	if err != nil {
		fmt.Fprintf(stderr, "tapir: %v\n", err)
		return exitError
	}
	for _, diagnostic := range diagnostics {
		fmt.Fprintln(stderr, diagnostic)
	}
	if diagnostics.HasErrors() {
		return exitError
	}

	env := make(map[string]string, len(project.Env))
	for _, variable := range project.Env {
		if value, ok := os.LookupEnv(variable.Name); ok {
			env[variable.Name] = value
		}
	}
	result, err := engine.Run(ctx, project, engine.Options{
		Drivers: protocol.NewRegistry(httpdriver.New(nil)),
		Env:     env,
	})
	if err != nil {
		fmt.Fprintf(stderr, "tapir: %v\n", err)
		return exitError
	}
	printReport(stdout, result)
	if *reportPath != "" {
		if err := writeJSONReport(*reportPath, result); err != nil {
			fmt.Fprintf(stderr, "tapir: write report: %v\n", err)
			return exitError
		}
		fmt.Fprintf(stdout, "JSON report: %s\n", *reportPath)
	}
	switch result.Status {
	case report.Passed:
		return exitPassed
	case report.Failed:
		return exitFailed
	default:
		return exitError
	}
}

func writeJSONReport(path string, result *report.Run) error {
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(append(data, '\n'))
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

func printReport(w io.Writer, result *report.Run) {
	if result.Root != nil {
		printGroup(w, "", result.Root)
	}
	if result.Error != "" {
		fmt.Fprintln(w, result.Error)
	}
	counts := result.Summary.Steps
	fmt.Fprintf(w, "\nRun %s (%d ms): %d passed, %d failed, %d errors, %d skipped, %d ignored\n",
		result.Status, time.Duration(result.Duration).Milliseconds(),
		counts.Passed, counts.Failed, counts.Error, counts.Skipped, result.Summary.IgnoredSteps)
}

func printGroup(w io.Writer, indent string, group *report.Group) {
	fmt.Fprintf(w, "%s[%s] %s\n", indent, group.Status, group.Path)
	if group.Error != "" {
		fmt.Fprintf(w, "%s  %s\n", indent, group.Error)
	}
	printScenarios(w, indent+"  ", "setup", group.Setup)
	printScenarios(w, indent+"  ", "main", group.Main)
	for _, child := range group.Groups {
		printGroup(w, indent+"  ", child)
	}
	printScenarios(w, indent+"  ", "teardown", group.TearDown)
	if group.TearDownFailed {
		fmt.Fprintf(w, "%s  Warning: teardown failed\n", indent)
	}
}

func printScenarios(w io.Writer, indent, phase string, scenarios []*report.Scenario) {
	for _, scenario := range scenarios {
		fmt.Fprintf(w, "%s[%s] %s %s\n", indent, scenario.Status, phase, scenario.Alias)
		if scenario.Error != "" {
			fmt.Fprintf(w, "%s  %s\n", indent, scenario.Error)
		}
		for _, step := range scenario.Steps {
			label := step.RequestID
			if step.Request != nil {
				label = step.Request.Line
			}
			ignored := ""
			if step.Ignored {
				ignored = " (ignored)"
			}
			fmt.Fprintf(w, "%s  [%s%s] %s — %s", indent, step.Status, ignored, step.ID, label)
			if step.Response != nil {
				fmt.Fprintf(w, " -> %d", step.Response.Status)
			}
			fmt.Fprintln(w)
			if step.Error != "" {
				fmt.Fprintf(w, "%s    %s\n", indent, step.Error)
			}
			for _, assertion := range step.Assertions {
				if !assertion.Passed {
					fmt.Fprintf(w, "%s    %s %s: %s\n", indent, assertion.Path, assertion.Op, assertion.Message)
				}
			}
		}
	}
}
