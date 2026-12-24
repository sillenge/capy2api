package pool

import (
	"context"
	"encoding/json"
	"os"
	"time"

	"capy-proxy/internal/register"
)

type loginInput struct {
	AccountID, Email, Name, Group string
	Mode                          string
	Cookie                        *string
	SignupPassword                *string `json:"signupPassword"`
	Password                      *string `json:"password"`
	UseSavedMailbox               bool
	UseSavedPassword              bool
	Mailbox                       map[string]json.RawMessage
	normalizedMailbox             *mailboxConfig
}

type loginPrompt struct {
	Strategy    string   `json:"strategy"`
	Second      bool     `json:"second"`
	Attempt     int      `json:"attempt"`
	Error       *string  `json:"error"`
	Destination string   `json:"destination"`
	Fields      []string `json:"fields,omitempty"`
	HasQR       bool     `json:"hasQr,omitempty"`
}

type jobView struct {
	BrowserSignup    bool              `json:"browserSignup,omitempty"`
	Preview          bool              `json:"preview,omitempty"`
	Mode             string            `json:"mode,omitempty"`
	SimulationStatus string            `json:"simulationStatus,omitempty"`
	CleanupStatus    string            `json:"cleanupStatus,omitempty"`
	ID               string            `json:"id"`
	AccountID        string            `json:"accountId"`
	Existing         bool              `json:"existing"`
	Name             string            `json:"name"`
	Email            string            `json:"email"`
	Method           string            `json:"method"`
	Signup           bool              `json:"signup,omitempty"`
	State            string            `json:"state"`
	Pool             string            `json:"pool,omitempty"`
	Prompt           *loginPrompt      `json:"prompt"`
	Message          string            `json:"message"`
	Progress         loginProgressStep `json:"progress"`
	MailScan         *mailboxScan      `json:"mailScan,omitempty"`
}

type loginJob struct {
	browserSignup    *register.Signup
	browserMailbox   *browserTestMailbox
	browserReply     func(string) error
	browserAbort     error
	browserLog       []string
	view             jobView
	history          []loginProgressStep
	account          Account
	cookie           *string
	signupPassword   *string
	password         *string
	accountPassword  string
	mailbox          *mailboxConfig
	usesSavedMailbox bool
	lock             *os.File
	expires          time.Time
	pool             string
	slot             int
	slotHeld         bool
	windowTotal      int
	phase            string
	started          bool
	browserRoot      string
	cancel           context.CancelFunc
	cancelled        bool
	qr               []byte
	input            *json.Encoder
	done             chan struct{}
}

func browserSignupJob(j *loginJob) bool {
	return j.view.Signup && (j.view.Mode == register.ModeCLI || j.view.Mode == register.ModeWindow)
}

func jobPool(j *loginJob) string {
	if j.pool != "" {
		return j.pool
	}
	if j.phase == "waiting_login" {
		return "login"
	}
	if j.view.Signup {
		return "registration"
	}
	return "login"
}

func browserJob(j *loginJob) bool {
	return j.view.Method == browserTestMethod || browserSignupJob(j)
}

func browserSignupInput(in loginInput) bool {
	return in.SignupPassword != nil && (in.Mode == register.ModeCLI || in.Mode == register.ModeWindow)
}
