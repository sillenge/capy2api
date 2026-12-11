package pool

import (
	"encoding/json"
	"net/http"

	"capy-proxy/internal/server"
)

func (a *admin) enqueueLogin(w http.ResponseWriter, r *http.Request) error {
	var in loginInput
	if err := readInput(w, r, inputLimit, &in); err != nil {
		return err
	}
	jobs, _, err := a.jobs.enqueue([]loginInput{in}, false)
	if err != nil {
		return err
	}
	server.JSON(w, http.StatusAccepted, jobs[0])
	return nil
}

func (a *admin) importAccounts(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Source  string
		Mailbox map[string]json.RawMessage
	}
	if err := readInput(w, r, 2<<20, &in); err != nil {
		return err
	}
	inputs, duplicates, err := parseMailboxImport(in.Source, in.Mailbox)
	if err != nil {
		return err
	}
	jobs, queuedDuplicates, err := a.jobs.enqueue(inputs, true)
	if err != nil {
		return err
	}
	server.JSON(w, http.StatusAccepted, map[string]any{"jobs": jobs, "duplicates": append(duplicates, queuedDuplicates...)})
	return nil
}

func (a *admin) loginJob(w http.ResponseWriter, r *http.Request) error {
	detail, err := a.jobs.detail(r.PathValue("id"), adminSessionID(r))
	if err != nil {
		return err
	}
	server.JSON(w, http.StatusOK, detail)
	return nil
}

func (a *admin) loginQR(w http.ResponseWriter, r *http.Request) error {
	qr, err := a.jobs.qrImage(r.PathValue("id"))
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", mailQRType(qr))
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	_, _ = w.Write(qr)
	return nil
}

func (a *admin) submitLoginCode(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Code string }
	if err := readInput(w, r, inputLimit, &in); err != nil {
		return err
	}
	code, err := requestText(in.Code, "验证码", 256)
	if err != nil {
		return err
	}
	view, err := a.jobs.submitCode(r.PathValue("id"), code)
	if err != nil {
		return err
	}
	server.JSON(w, http.StatusOK, view)
	return nil
}

func (a *admin) submitLoginProfile(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Fields map[string]string }
	if err := readInput(w, r, inputLimit, &in); err != nil {
		return err
	}
	view, err := a.jobs.submitProfile(r.PathValue("id"), in.Fields)
	if err != nil {
		return err
	}
	server.JSON(w, http.StatusOK, view)
	return nil
}

func (a *admin) cancelLogin(w http.ResponseWriter, r *http.Request) error {
	done, err := a.jobs.cancelJob(r.PathValue("id"))
	if err != nil {
		return err
	}
	select {
	case <-done:
		writeOK(w)
	case <-r.Context().Done():
	}
	return nil
}
