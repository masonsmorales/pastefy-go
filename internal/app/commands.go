package app

import (
	"fmt"
	"io"
	"sort"
	"sync"
)

// Command is a command-line subcommand (pastefy <name> ...).
type Command struct {
	Name        string
	Description string
	// Run gets the arguments after the command name and returns the exit code.
	Run func(a *App, args []string) int
}

var (
	cmdMu    sync.Mutex
	commands = map[string]Command{}
)

// AddCommand registers a subcommand.
func AddCommand(c Command) {
	cmdMu.Lock()
	defer cmdMu.Unlock()
	commands[c.Name] = c
}

// LookupCommand returns a registered subcommand.
func LookupCommand(name string) (Command, bool) {
	cmdMu.Lock()
	defer cmdMu.Unlock()
	c, ok := commands[name]
	return c, ok
}

// Usage prints the list of subcommands.
func Usage(w io.Writer) {
	cmdMu.Lock()
	defer cmdMu.Unlock()
	fmt.Fprintln(w, "Usage: pastefy [-hV] [COMMAND]")
	fmt.Fprintln(w, "Command line interface for Pastefy")
	fmt.Fprintln(w, "  -h, --help      Show this help message and exit.")
	fmt.Fprintln(w, "  -V, --version   Print version information and exit.")
	fmt.Fprintln(w, "Commands:")
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(w, "  %-20s %s\n", n, commands[n].Description)
	}
}

// BeforeServe adds a step that runs when the server starts (after the routes are set up, before it listens),
// for example creating the local admin account.
func (a *App) BeforeServe(f func()) {
	a.mu.Lock()
	a.beforeServe = append(a.beforeServe, f)
	a.mu.Unlock()
}

// RunBeforeServe runs the BeforeServe steps.
func (a *App) RunBeforeServe() {
	a.mu.Lock()
	steps := append([]func(){}, a.beforeServe...)
	a.mu.Unlock()
	for _, s := range steps {
		s()
	}
}
