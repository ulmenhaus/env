package main

import (
	"github.com/jroimartin/gocui"
	"github.com/spf13/cobra"
	"github.com/ulmenhaus/env/img/jql/cli"
	"github.com/ulmenhaus/env/img/runner/ui"
	"github.com/ulmenhaus/env/lib/go/fds"
)

func main() {
	err := runExecute()
	if err != nil {
		panic(err)
	}
}

func runExecute() error {
	cfg := &cli.JQLConfig{}

	var cmd = &cobra.Command{
		Use:   "runner",
		Short: "Presents a convenient view for opening the resources associated with a timedb entry",
	}
	cfg.Register(cmd.Flags())

	var jqlBinDir, initResource, initQuery, initType, initTaskPK string

	cmd.Flags().StringVarP(&jqlBinDir, "jql-bin-dir", "d", "", "Directory containing jql binaries")
	cmd.Flags().StringVarP(&initResource, "init-resource", "r", "", "The resource to start at")
	cmd.Flags().StringVarP(&initQuery, "init-query", "q", "", "The initial search query")
	cmd.Flags().StringVarP(&initType, "init-type", "e", "", "The initially selected type of resource")
	cmd.Flags().StringVar(&initTaskPK, "init-task-pk", "", "The pk of the task this runner was opened for, used e.g. to attach procedure steps as checks")

	if err := cmd.Execute(); err != nil {
		return err
	}
	g, err := gocui.NewGui(gocui.OutputNormal)
	if err != nil {
		return err
	}
	// keep programs the tool runs from inheriting its terminal
	fds.CloseOnExecAll()
	closed := false
	closeGui := func() {
		if !closed {
			g.Close()
			closed = true
		}
	}
	defer closeGui()

	dbms, err := cfg.InitDBMS()
	if err != nil {
		return err
	}
	// TODO decent amount of common set-up logic here to maybe break into a common subroutine
	mv, err := ui.NewMainView(g, dbms, jqlBinDir, clientArgs(cfg), initResource, initQuery, initType, initTaskPK)
	if err != nil {
		return err
	}
	// If there's only one procedure or template for the task just run it
	if action := mv.AutoRun(); action != nil {
		closeGui()
		return action()
	}
	g.InputEsc = true

	g.SetManagerFunc(mv.Layout)

	err = mv.SetKeyBindings(g)
	if err != nil {
		return err
	}

	if err := g.SetKeybinding("", gocui.KeyCtrlC, gocui.ModNone, quit); err != nil {
		return err
	}

	if err := g.MainLoop(); err != nil && err != gocui.ErrQuit {
		return err
	}
	if mv.PostAction != nil {
		closeGui()
		return mv.PostAction()
	}
	return nil
}

// clientArgs returns the flags for jql to connect to the same database as the
// runner
func clientArgs(cfg *cli.JQLConfig) []string {
	args := []string{"--mode", cfg.Mode}
	if cfg.Addr != "" {
		args = append(args, "--addr", cfg.Addr)
	}
	if cfg.Path != "" {
		args = append(args, "--path", cfg.Path)
	}
	if cfg.TLSCert != "" {
		args = append(args, "--tls-cert", cfg.TLSCert, "--tls-key", cfg.TLSKey, "--tls-ca", cfg.TLSCA)
	}
	return args
}

func quit(g *gocui.Gui, v *gocui.View) error {
	return gocui.ErrQuit
}
