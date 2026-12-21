package pool

import (
	"context"
	"testing"

	"capy-proxy/internal/register"
)

func TestBrowserSignupModeValidation(t *testing.T) {
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	password := "independent-signup-password"
	newQueue := func(enabled bool) *loginQueue {
		r := &runtime{options: Options{Data: t.TempDir()}}
		if enabled {
			r.browser = &register.Config{}
		}
		return newLoginQueue(context.Background(), r)
	}
	cases := []struct {
		name    string
		enabled bool
		input   loginInput
		status  int
	}{
		{"browser disabled", false, loginInput{Email: "mode@example.test", SignupPassword: &password, Mode: register.ModeCLI}, 409},
		{"window needs display", true, loginInput{Email: "mode@example.test", SignupPassword: &password, Mode: register.ModeWindow}, 409},
		{"mode only for signup", true, loginInput{Email: "mode@example.test", Mode: register.ModeCLI}, 400},
		{"unknown mode", true, loginInput{Email: "mode@example.test", SignupPassword: &password, Mode: "headless"}, 400},
		{"api alias stays direct", true, loginInput{Email: "mode@example.test", SignupPassword: &password, Mode: "api"}, 0},
		{"cli signup", true, loginInput{Email: "mode@example.test", SignupPassword: &password, Mode: register.ModeCLI}, 0},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			q := newQueue(tt.enabled)
			job, err := q.prepare(tt.input, &Pool{})
			if tt.status != 0 {
				if err == nil {
					t.Fatal("invalid browser signup mode accepted")
				}
				if got := err.(apiError).status; got != tt.status {
					t.Fatalf("status = %d, want %d: %v", got, tt.status, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer job.lock.Close()
			if tt.input.Mode == register.ModeCLI {
				if !browserSignupJob(job) || job.browserSignup == nil || job.view.Mode != register.ModeCLI {
					t.Fatalf("browser signup not prepared: %+v", job.view)
				}
			} else if browserSignupJob(job) || job.browserSignup != nil || job.view.Mode != "" {
				t.Fatalf("api signup unexpectedly uses browser: %+v", job.view)
			}
		})
	}
}

func TestRegistrationSlotsReleaseWhenBatchEnds(t *testing.T) {
	q := newLoginQueue(context.Background(), &runtime{browser: &register.Config{}})
	defer q.close()
	q.registrationActive = 2
	first := &loginJob{view: jobView{ID: "first"}, pool: "registration"}
	second := &loginJob{view: jobView{ID: "second"}, pool: "registration"}
	q.reserveRegistrationSlot(first)
	q.reserveRegistrationSlot(second)
	if first.slot != 0 || second.slot != 1 || !first.slotHeld || !second.slotHeld {
		t.Fatalf("unexpected slot assignment: %d/%v %d/%v", first.slot, first.slotHeld, second.slot, second.slotHeld)
	}
	q.releasePool(first)
	if q.registrationSlots[0] || !q.registrationSlots[1] || first.slotHeld || q.registrationActive != 1 {
		t.Fatalf("first slot not released independently")
	}
	// A queued batch reuses the freed slot for its next browser.
	third := &loginJob{view: jobView{ID: "third"}, pool: "registration"}
	q.registrationActive++
	q.reserveRegistrationSlot(third)
	if third.slot != 0 {
		t.Fatalf("freed slot was not reused: %d", third.slot)
	}
	q.releasePool(second)
	q.releasePool(third)
	for i, held := range q.registrationSlots {
		if held {
			t.Fatalf("slot %d retained after queue drained", i)
		}
	}
	if q.registrationActive != 0 {
		t.Fatalf("registration pool not drained: %d", q.registrationActive)
	}
}
