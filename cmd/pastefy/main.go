// Command pastefy is the Pastefy server and its command-line tools.
//
//	pastefy start                    start the server
//	pastefy automigrate              create or update the database tables
//	pastefy admin set-password       set a local account's password
//
// Run "pastefy --help" for the full list.
package main

import (
	"fmt"
	"log"
	"os"
	"strings"
	// Time zone names work even where the system has no zone database
	_ "time/tzdata"

	"github.com/masonsmorales/pastefy-go/internal/app"
	"github.com/masonsmorales/pastefy-go/internal/config"
	"github.com/masonsmorales/pastefy-go/internal/features"
	"github.com/masonsmorales/pastefy-go/internal/logging"
	"github.com/masonsmorales/pastefy-go/web"
)

// Version is the release, set at build time with -ldflags "-X main.Version=...".
var Version = "7.0.0"

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	log.SetFlags(0)
	// Log lines carry a full timestamp with time zone. Interactive commands and help output are left as they are.
	if len(args) > 0 && args[0] != "admin" && !strings.HasPrefix(args[0], "-") {
		logging.Install()
	}
	help := len(args) > 0 && (args[0] == "-h" || args[0] == "--help")
	if len(args) > 0 && (args[0] == "-V" || args[0] == "--version") {
		fmt.Println("Pastefy " + Version)
		return 0
	}

	cfg := config.Load(".env", os.Environ(), func(msg string) { log.Println(msg) })
	a, err := app.New(cfg)
	if err != nil {
		if help {
			// Without a database only the built-in commands can be listed
			registerCommands()
			app.Usage(os.Stdout)
			return 0
		}
		log.Printf("Can't start: %v (set DATABASE_DRIVER to mysql or sqlite)", err)
		return 1
	}
	defer a.DB.Close()
	if err := a.Migrate(false); err != nil {
		log.Printf("Database migration failed: %v", err)
		return 1
	}

	a.SetupMiddleware()
	features.Register(a)
	a.SetupWeb(web.FS(), app.LoadPlugins("plugins"))
	registerCommands()

	if len(args) == 0 || help {
		app.Usage(os.Stdout)
		return 0
	}
	cmd, ok := app.LookupCommand(args[0])
	if !ok {
		fmt.Fprintf(os.Stderr, "Unmatched argument: '%s'\n", args[0])
		app.Usage(os.Stderr)
		return 2
	}
	return cmd.Run(a, args[1:])
}

func registerCommands() {
	app.AddCommand(app.Command{
		Name:        "start",
		Description: "Start the server",
		Run: func(a *app.App, args []string) int {
			log.Println("Start server")
			a.RunBeforeServe()
			if err := a.Run(); err != nil {
				log.Printf("Server stopped: %v", err)
				return 1
			}
			return 0
		},
	})
	app.AddCommand(app.Command{
		Name:        "automigrate",
		Description: "Create or update the database tables to the latest version",
		Run: func(a *app.App, args []string) int {
			log.Println("Automigrate")
			if err := a.Migrate(true); err != nil {
				log.Printf("Migration failed: %v", err)
				return 1
			}
			log.Println("Automigrated")
			return 0
		},
	})
}
