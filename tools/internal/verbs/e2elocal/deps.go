package e2elocal

// deps.go — the real implementations of the seams: processes and HTTP.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"time"

	"github.com/akamai-consulting/lke-landing-zone/tools/internal/shared/envreq"
	"github.com/akamai-consulting/lke-landing-zone/tools/internal/shared/tokenprobe"
	"github.com/akamai-consulting/lke-landing-zone/tools/internal/verbs/doctor"
)

// OSExec runs an Invocation as real processes. Output streams to the
// terminal; with PipeTo, the first command's stdout feeds the second.
func OSExec(ctx context.Context, inv Invocation) (string, error) {
	if len(inv.Argv) == 0 {
		return "", errors.New("empty command")
	}
	cmd := exec.CommandContext(ctx, inv.Argv[0], inv.Argv[1:]...)
	cmd.Dir, cmd.Env, cmd.Stdin, cmd.Stderr = inv.Dir, inv.Env, nil, os.Stderr
	var captured bytes.Buffer
	switch {
	case inv.PipeTo != nil:
		next := exec.CommandContext(ctx, inv.PipeTo[0], inv.PipeTo[1:]...)
		next.Dir, next.Env, next.Stdout, next.Stderr = inv.Dir, inv.Env, os.Stdout, os.Stderr
		pipe, err := cmd.StdoutPipe()
		if err != nil {
			return "", err
		}
		next.Stdin = pipe
		if err := next.Start(); err != nil {
			return "", err
		}
		if err := cmd.Start(); err != nil {
			_ = next.Process.Kill()
			_ = next.Wait()
			return "", err
		}
		errA := cmd.Wait()
		errB := next.Wait()
		if errA != nil {
			return "", fmt.Errorf("%s: %w", inv.Argv[0], errA)
		}
		if errB != nil {
			return "", fmt.Errorf("%s: %w", inv.PipeTo[0], errB)
		}
		return "", nil
	case inv.Capture:
		cmd.Stdout = io.MultiWriter(&captured, os.Stdout)
	default:
		cmd.Stdout = os.Stdout
	}
	err := cmd.Run()
	return captured.String(), err
}

// NetHTTP performs a request with a timeout. Response bodies are capped: the
// only bodies read are a commit lookup and a registry token.
func NetHTTP(ctx context.Context, method, url string, headers map[string]string) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("User-Agent", "llz-e2e-local")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, body, err
}

// DoctorProbe is ProbeFunc as `llz doctor` answers it. No GitHub live state is
// passed: a local run reads only local values, so a credential absent here is
// absent, not "set on GitHub".
func DoctorProbe(reqs []envreq.Requirement, secrets, vars map[string]string, cc tokenprobe.CapContext) (map[string]tokenprobe.TokenValidity, map[string][]tokenprobe.CapabilityResult) {
	none := envreq.NewLiveState(nil, nil, nil, nil)
	validity, _ := doctor.ProbeTokenValidities(reqs, secrets, vars, none, vars["GHCR_USERNAME"])
	caps, _ := doctor.ProbeTokenCapabilities(reqs, secrets, vars, none, cc)
	return validity, caps
}
