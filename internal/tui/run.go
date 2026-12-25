package tui

import (
	"context"
	"io"

	tea "charm.land/bubbletea/v2"
)

func Run(ctx context.Context, b Backend, home string, in io.Reader, out io.Writer) error {
	work, cancel := context.WithCancel(context.WithoutCancel(ctx))
	m := New(work, b, home)
	p := tea.NewProgram(m, tea.WithInput(in), tea.WithOutput(out), tea.WithoutSignalHandler())
	stop := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			p.Send(shutdownMsg{})
		case <-stop:
		}
	}()
	_, err := p.Run()
	close(stop)
	cancel()
	m.wg.Wait()
	return err
}
