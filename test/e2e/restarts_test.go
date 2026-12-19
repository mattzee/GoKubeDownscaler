//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The downscaler exits when it hits an error it cannot carry on from, and
// Kubernetes restarts it. A restart in the middle of a run can go unnoticed by
// every other check, since the restarted downscaler picks up where it left off,
// so the run fails if it happened, and shows why.

// restartBaseline is each downscaler pod's restart count when the tests start,
// so restarts from before the run (E2E_SKIP_SETUP=1) are not counted.
var restartBaseline map[string]int32

func downscalerPods(ctx context.Context) ([]corev1.Pod, error) {
	pods, err := k8s.kube.CoreV1().Pods(downscalerNamespace).List(ctx, metav1.ListOptions{
		LabelSelector: "app.kubernetes.io/instance=" + release,
	})
	if err != nil {
		return nil, fmt.Errorf("list downscaler pods: %w", err)
	}

	return pods.Items, nil
}

func restartCount(pod *corev1.Pod) int32 {
	var count int32
	for _, status := range pod.Status.ContainerStatuses {
		count += status.RestartCount
	}

	return count
}

func recordRestartBaseline(ctx context.Context) error {
	pods, err := downscalerPods(ctx)
	if err != nil {
		return err
	}

	restartBaseline = make(map[string]int32, len(pods))
	for i := range pods {
		restartBaseline[pods[i].Name] = restartCount(&pods[i])
	}

	return nil
}

// expectNoDownscalerRestarts fails if any downscaler pod restarted during the
// run, with the reason it stopped and the last lines it wrote before stopping.
func expectNoDownscalerRestarts(t *testing.T) {
	ctx := t.Context()

	t.Logf("check: the downscaler did not restart during the run")

	pods, err := downscalerPods(ctx)
	if err != nil {
		t.Fatalf("      FAILED: %v", err)
	}

	restarted := false

	for i := range pods {
		pod := &pods[i]

		extra := restartCount(pod) - restartBaseline[pod.Name]
		if extra <= 0 {
			continue
		}

		restarted = true

		t.Errorf("      FAILED: pod %s restarted %d time(s) during the run", pod.Name, extra)

		for _, status := range pod.Status.ContainerStatuses {
			if ended := status.LastTerminationState.Terminated; ended != nil {
				t.Logf("      last stop: %s, exit code %d, at %s", ended.Reason, ended.ExitCode,
					ended.FinishedAt.Local().Format("15:04:05"))
			}
		}

		t.Logf("      last lines before it stopped:\n%s", indent(previousLogTail(ctx, pod.Name, 15)))
	}

	if restarted {
		t.Logf("      the full log, including every restart, is in %s", downscalerLogPath())
		return
	}

	t.Logf("      done: no restarts")
}

// previousLogTail is the end of the log the pod's container wrote before its
// last restart.
func previousLogTail(ctx context.Context, pod string, lines int64) string {
	raw, err := k8s.kube.CoreV1().Pods(downscalerNamespace).
		GetLogs(pod, &corev1.PodLogOptions{Previous: true, TailLines: &lines}).DoRaw(ctx)
	if err != nil {
		return "(could not read it: " + err.Error() + ")"
	}

	out := make([]string, 0, lines)

	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		formatted, _ := formatLogLine(line, 0)
		out = append(out, formatted)
	}

	return strings.Join(out, "\n")
}

func indent(text string) string {
	return "        " + strings.ReplaceAll(text, "\n", "\n        ")
}
