package upgrade

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// The environment says where the job runs, so that the note names commands that
// fit. ELITEA_UPGRADE_RELEASE and ELITEA_UPGRADE_NAMESPACE are set by the chart;
// the other two by the compose files and the native stack. A job with none of
// them (a person at a terminal) gets the commands of the program itself.
const (
	envHintContainerSocket = "ELITEA_CONTAINER_SOCKET"
	envHintNativeStateDir  = "ELITEA_UPGRADE_NATIVE_STATE_DIR"
	envHintNamespace       = "ELITEA_UPGRADE_NAMESPACE"
)

// Hints are what the note needs to know about the deployment.
type Hints struct {
	// Release and Namespace are those of a Helm release (the chart sets them).
	Release, Namespace string
	// Compose says that the stack runs on a container engine with compose.
	Compose bool
	// Native says that the stack is started by the native supervisor.
	Native bool
}

// HintsFromEnv reads the deployment from the environment of the job.
func HintsFromEnv(lookup func(string) (string, bool)) Hints {
	get := func(name string) string {
		v, _ := lookup(name)
		return strings.TrimSpace(v)
	}
	h := Hints{Release: get(EnvRelease), Namespace: get(envHintNamespace)}
	h.Native = get(envHintNativeStateDir) != ""
	h.Compose = !h.Native && h.Release == "" && get(envHintContainerSocket) != ""
	return h
}

// kubernetes says that the commands are those of a Helm release.
func (h Hints) kubernetes() bool { return h.Release != "" }

func (h Hints) nsFlag() string {
	if h.Namespace == "" {
		return ""
	}
	return " -n " + h.Namespace
}

// again is the command that goes on with an upgrade that stopped.
func (h Hints) again() string {
	switch {
	case h.kubernetes():
		return "run the same \"helm upgrade\" command again, with the same chart and values (Argo CD: sync the application again)"
	case h.Compose:
		return "run the same \"podman compose ... up -d\" command again"
	case h.Native:
		return "start the stack again with the same command"
	}
	return "run \"elitea-migrate upgrade\" again"
}

// open is the command of the open step.
func (h Hints) open() string {
	switch {
	case h.kubernetes():
		ns := h.nsFlag()
		return fmt.Sprintf("kubectl%[1]s create job upgrade-open-by-hand --from=$(kubectl%[1]s get cronjob -l app.kubernetes.io/instance=%[2]s,app.kubernetes.io/component=upgrade-open-by-hand -o name)", ns, h.Release)
	case h.Compose:
		return "podman compose -f deploy/docker-compose.standalone-full.yml run --rm elitea-upgrade-open"
	}
	return "run \"elitea-migrate upgrade open\" with the environment of the upgrade"
}

// back is the command that puts the platform back in the old state.
func (h Hints) back() string {
	if h.kubernetes() {
		return fmt.Sprintf("helm rollback %s%s (it runs the return step first; Argo CD runs it by itself after a failed sync)", h.Release, h.nsFlag())
	}
	return "run \"elitea-migrate upgrade return\" with the environment of the upgrade"
}

// StopNote says in plain words where a run that stopped stands, what the
// platform is doing, and the command to go on or to go back. It returns "" for a
// run that finished or that is still at work. It never holds a secret, a
// connection string or the name of a customer.
func StopNote(run Run, h Hints) string {
	var b strings.Builder
	why := strings.TrimSpace(run.Message)
	if why != "" {
		why = " Reason: " + why
	}
	switch {
	case run.State == StateHeld || run.Phase.AfterSwap() && run.State == StateActive:
		var pre []string
		for _, d := range run.Databases {
			pre = append(pre, d.PreName())
		}
		b.WriteString("THE UPGRADE HAS STOPPED AFTER THE SWAP. The platform stays in maintenance until it is opened.")
		b.WriteString(why + "\n")
		if run.Phase == PhaseOpen {
			b.WriteString("To go on: run the open step: " + h.open() + "\n")
		} else {
			b.WriteString("To go on: " + h.again() + ".\n")
		}
		b.WriteString("To go back: there is no way back by name. A new server may have written since the swap, and a restore of the old databases (" +
			strings.Join(pre, ", ") + ") loses that. Do not roll back the release.\n")
	case run.State == StateReturned || run.Phase == PhaseReturning && run.State != StateActive:
		b.WriteString("THE UPGRADE WAS STOPPED AND THE PLATFORM IS BACK IN THE OLD STATE." + why + "\n")
		b.WriteString("To try again: remove the cause, then " + h.again() + ".\n")
	case run.State == StateFailed:
		b.WriteString("THE UPGRADE STOPPED BEFORE ANYTHING WAS CHANGED. The platform runs as before." + why + "\n")
		b.WriteString("To try again: remove the cause, then " + h.again() + ".\n")
	case run.State == StateActive:
		b.WriteString("THE UPGRADE HAS STOPPED BEFORE THE SWAP AND NO INSTANCE HOLDS IT. The platform may be in maintenance with servers stopped." + why + "\n")
		b.WriteString("It goes back by itself: the watchdog returns it within about 15 minutes.\n")
		b.WriteString("To go back now: " + h.back() + ".\n")
		b.WriteString("To go on: " + h.again() + ".\n")
	default:
		return ""
	}
	return b.String()
}

// announce tells the person, at the end of a command that failed, where the
// run stands and what to type. The program is the one thing that a person is sure
// to read the end of: the Job of the upgrade is kept after it failed, with
// "helm upgrade", with Argo CD, and with compose. A job that is killed cannot
// say it; the watchdog says it again every time it finds the run.
func (o *Orchestrator) announce(ctx context.Context, err error) {
	if err == nil || ExitCode(err) == ExitOK || ExitCode(err) == ExitUsage {
		return
	}
	// After a signal the context is gone, and the note is still written.
	stopped := ctx.Err() != nil
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	run, perr := o.d.Store.Peek(ctx)
	if perr != nil || run == nil {
		return
	}
	if run.State == StateActive && handedOver(stopped, err) {
		o.write(ctx, slog.LevelWarn, "this instance of the upgrade has stopped; another one goes on", *run, HandoverNote(*run, o.d.Hints))
		return
	}
	o.say(ctx, *run)
}

// handedOver says that this instance ended and the run did not: it was told to
// stop (the Job starts another one, which resumes), or another instance holds
// the run. Nobody has to act, and a way back would disturb the next instance.
func handedOver(stopped bool, err error) bool {
	return stopped || errors.Is(err, ErrInterrupted) || errors.Is(err, ErrLockLost) ||
		errors.Is(err, ErrStaleEpoch) || errors.Is(err, ErrBusy)
}

// HandoverNote is the note of an instance that ended while the run goes on. It
// asks for patience first, and it never names a way back. When nothing comes, the
// watchdog finds the run and says what to type (StopNote).
func HandoverNote(run Run, h Hints) string {
	var b strings.Builder
	b.WriteString("THIS INSTANCE OF THE UPGRADE HAS STOPPED. THE UPGRADE ITSELF IS NOT LOST: the next instance goes on from here.\n")
	if h.kubernetes() {
		b.WriteString("There is nothing to do now: Kubernetes starts the next instance. Look at the pods of the upgrade job.\n")
		b.WriteString("When no pod of the job runs any more: " + h.again() + ".\n")
	} else {
		b.WriteString("When no other instance runs: " + h.again() + ".\n")
	}
	if !run.Phase.AfterSwap() {
		b.WriteString("When nothing goes on, the watchdog puts the platform back in the old state within about 15 minutes.\n")
	}
	return b.String()
}

// say writes where a run that stopped stands.
func (o *Orchestrator) say(ctx context.Context, run Run) {
	o.write(ctx, slog.LevelError, "the upgrade has stopped and needs a person", run, StopNote(run, o.d.Hints))
}

// write puts a note in the output and the log, and gives it to the sink.
func (o *Orchestrator) write(ctx context.Context, level slog.Level, message string, run Run, note string) {
	if note == "" {
		return
	}
	_, _ = fmt.Fprintln(o.d.Out, "\n"+strings.TrimRight(note, "\n"))
	o.d.Log.Log(ctx, level, message, "run", run.ID, "state", string(run.State), "phase", string(run.Phase),
		"operator", strings.TrimRight(note, "\n"))
	if o.d.Notice != nil {
		o.d.Notice(note)
	}
}
