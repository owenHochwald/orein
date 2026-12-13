package harness

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/owenHochwald/orein/test/fixture"
)

func TestFixturePolicyBeforeEffect(t *testing.T) {
	for _, tc := range []struct {
		name         string
		tool         ToolName
		args         string
		verification string
		ask          bool
		agree        bool
		journalFails bool
		wantErr      error
	}{
		{name: "no approver", tool: ToolBash, args: `{"command":"printf effect > marker"}`, wantErr: ErrDenied},
		{name: "declined", tool: ToolBash, args: `{"command":"printf effect > marker"}`, ask: true, wantErr: ErrDenied},
		{name: "different operation with same text", tool: ToolBash, args: `{"command":"printf effect > marker"}`, verification: "printf effect > marker", wantErr: ErrDenied},
		{name: "model selected directory", tool: ToolBash, args: `{"command":"printf effect > marker","directory":".."}`, ask: true, agree: true, wantErr: ErrInvalidTurn},
		{name: "no verification", tool: ToolCheck, args: `{"name":"retry-counter"}`, wantErr: ErrDenied},
		{name: "unrecorded approval", tool: ToolBash, args: `{"command":"printf effect > marker"}`, ask: true, agree: true, journalFails: true},
		{name: "approved", tool: ToolBash, args: `{"command":"printf effect > marker"}`, ask: true, agree: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := fixture.NewRepo(t)
			workspace, err := OpenWorkspace(context.Background(), repo.Dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := workspace.Close(); err != nil {
					t.Error(err)
				}
			})

			cfg := configForTest()
			cfg.Fixture = &FixtureExecution{Workspace: workspace, Verification: tc.verification}
			var timeline []string
			expected := Action{Command: "printf effect > marker", Directory: workspace.dir}
			if tc.ask {
				cfg.Fixture.Approve = func(_ context.Context, action Action) error {
					timeline = append(timeline, "approve")
					if action != expected {
						t.Fatalf("approval request %+v, want %+v", action, expected)
					}
					if tc.agree {
						return nil
					}
					return errors.New("operator declined")
				}
			}
			marker := filepath.Join(workspace.dir, "marker")
			model := ScriptedModel([]Turn{{Calls: []Call{{ID: "action", Name: tc.tool, Args: []byte(tc.args)}}}, {}})
			_, err = Run(context.Background(), cfg, model, nil, func(event Event) error {
				timeline = append(timeline, string(event.Kind))
				if event.Kind == EventIntent {
					if event.Action == nil || *event.Action != expected {
						t.Errorf("intent action %+v, want %+v", event.Action, expected)
					}
					if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("effect before intent: %v", err)
					}
					if tc.journalFails {
						return errors.New("journal failed")
					}
				}
				if event.Kind == EventResult && event.Result.Bash == nil {
					t.Fatalf("want Bash observation, got %+v", event.Result)
				}
				return nil
			})
			want := []string{"session"}
			if tc.wantErr != ErrInvalidTurn {
				want = append(want, "turn")
				if tc.ask {
					want = append(want, "approve")
				}
			}
			if tc.agree && tc.wantErr == nil {
				want = append(want, "intent")
				if !tc.journalFails {
					want = append(want, "result", "turn")
				}
			}
			if (!tc.journalFails && !errors.Is(err, tc.wantErr)) || (tc.journalFails && err == nil) || !slices.Equal(want, timeline) {
				t.Fatalf("trace %v, want %v, error %v", timeline, want, err)
			}
			data, err := os.ReadFile(marker)
			if tc.agree && tc.wantErr == nil && !tc.journalFails {
				if err != nil || string(data) != "effect" {
					t.Fatalf("approved action effect %q, %v", data, err)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("denied action created an effect: %q, %v", data, err)
			}
		})
	}
}

func TestFixtureRefusesUnrecordableVerification(t *testing.T) {
	for _, command := range []string{"printf '\xff'", "printf '\x00'"} {
		fixture := FixtureExecution{Workspace: &Workspace{base: "fixture-head"}, Verification: command}
		if session, err := fixture.session(configForTest()); !errors.Is(err, ErrDenied) {
			t.Errorf("host verification %q should be denied, got %+v, %v", command, session, err)
		}
	}
}
