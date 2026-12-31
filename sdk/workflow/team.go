package workflow

import (
	"context"
	"errors"
	"fmt"

	"github.com/tfukaza/zenloop/sdk"
)

// StartTeam starts the prepared members concurrently, waits for them to finish,
// and starts the lead. The lead records any queued answers before its first
// model call. Set ResumeOnChildReply to false on the lead for explicit starts.
func StartTeam(ctx context.Context, lead *sdk.Session, members []*sdk.Session, prompt string) (err error) {
	if ctx == nil || lead == nil {
		return errors.New("team start requires a context and a lead session")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, member := range members {
		if member == nil {
			return errors.New("team members must be prepared sessions")
		}
	}
	if len(members) == 0 {
		return lead.Start(prompt)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var started []*sdk.Session
	defer func() {
		if err == nil {
			return
		}
		cancel()
		for _, member := range started {
			member.Cancel()
		}
		for _, member := range started {
			err = errors.Join(err, member.WaitClosed(context.WithoutCancel(ctx)))
		}
	}()
	results := make(chan error, len(members))
	for _, member := range members {
		if err := ctx.Err(); err != nil {
			return err
		}
		outcome := make(chan error, 1)
		unsubscribe, err := member.RegisterCallbacks(sdk.SessionCallbacks{AfterTask: []sdk.AfterTaskCallback{func(result sdk.TaskResultContext) {
			if result.Agent.ID == member.ID() {
				select {
				case outcome <- result.Err:
				default:
				}
			}
		}}})
		if err != nil {
			return fmt.Errorf("register team member %s callbacks: %w", member.ID(), err)
		}
		defer unsubscribe()
		if err := member.Start(""); err != nil {
			return fmt.Errorf("start team member %s: %w", member.ID(), err)
		}
		started = append(started, member)
		go func() {
			_, err := member.Wait(ctx)
			if errors.Is(err, sdk.ErrAgentDeleted) {
				// A completed run can delete its session before Wait reads the
				// result. Its observer ran before the session could be removed.
				select {
				case err = <-outcome:
				default:
				}
			}
			if err != nil {
				err = fmt.Errorf("required team member %s: %w", member.ID(), err)
			}
			results <- err
		}()
	}
	for range started {
		if err := <-results; err != nil {
			return err
		}
	}

	// The idle delivery worker may still own the lead while recording a report.
	// Wait for that reservation without joining unrelated child runs.
	changes, err := lead.Observe(ctx)
	if err != nil {
		return err
	}
	defer changes.Close()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := lead.Start(prompt); !errors.Is(err, sdk.ErrBusy) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case _, open := <-changes.Changed:
			if !open {
				return sdk.ErrSessionClosed
			}
		}
	}
}
