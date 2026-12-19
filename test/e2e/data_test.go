//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The data checks write a record into every stateful service before it is
// scaled down, and read it back after it is scaled up, so a downscale that
// loses data fails the suite even when every pod comes back healthy.

const dataTimeout = 5 * time.Minute

// marker is the value written into every service; it changes on every run so
// data left over from an earlier run cannot make a check pass.
var marker = fmt.Sprintf("e2e-%d", time.Now().Unix())

// dataProbe writes the marker into one service and checks it can be read back.
type dataProbe struct {
	operator string // matches an operatorScenario name
	write    func(ctx context.Context) error
	read     check
}

func dataProbes() []dataProbe {
	return []dataProbe{
		{"rabbitmq", writeRabbitMQ, check{"RabbitMQ queue e2e-marker still holds its persistent message", readRabbitMQ}},
		{"elasticsearch", writeElasticsearch, check{"Elasticsearch document e2e-marker/1 still holds the marker", readElasticsearch}},
		{"redis", writeRedis, check{"every Redis replication pod still has key e2e:marker", readRedis}},
		{"redis", nil, check{"Redis Sentinel reports the current Redis master", sentinelKnowsMaster}},
		{"postgres", writePostgres, check{"Postgres table e2e_marker (Cluster pg) still holds the marker", readPostgres}},
		{"mongodb", writeMongo, check{"MongoDB collection e2e.marker still holds the marker", readMongo}},
	}
}

// writeTestData writes the marker into every service.
func writeTestData(ctx context.Context, t *testing.T) {
	t.Helper()

	ctx = withExecLog(ctx, t)

	for _, p := range dataProbes() {
		if p.write == nil {
			continue // a probe that only checks, such as the Sentinel one
		}

		t.Logf("data: write the marker %q for %s", marker, p.operator)
		err := p.write(ctx)
		verify(t, "wrote the marker for "+p.operator, err == nil, resultOf(err, marker))
	}

	// Read everything back once, so a later failure means the data was lost,
	// not that it was never there.
	expectData(t, "")
}

// expectData checks the marker can be read from every service, or only from
// one operator's services when operator is set.
func expectData(t *testing.T, operator string) {
	t.Helper()

	for _, p := range dataProbes() {
		if operator == "" || p.operator == operator {
			eventually(t, dataTimeout, p.read)
			// Run the read once more with its commands printed, so the output
			// shows what was asked of the service and what it answered.
			t.Logf("data: read back: %s", p.read.name)
			p.read.ok(withExecLog(context.Background(), t))
		}
	}
}

// quietly drops the command logger, for calls whose failure is expected and
// harmless, so they do not show up as FAILED in the output.
func quietly(ctx context.Context) context.Context {
	return context.WithValue(ctx, execLogKey{}, nil)
}

// podExec runs a command in a container of a pod in the test namespace and
// returns its output.
func podExec(ctx context.Context, pod, container string, command ...string) (string, error) {
	args := append([]string{"--context", k8s.context, "-n", testNamespace, "exec", pod, "-c", container, "--"}, command...)

	var stdout, stderr bytes.Buffer

	cmd := exec.CommandContext(ctx, "kubectl", args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	if err != nil {
		err = fmt.Errorf("%s: %w: %s", maskSecrets(strings.Join(command, " ")), err, strings.TrimSpace(stderr.String()))
	}

	logExec(ctx, pod, command, stdout.String(), err)

	return strings.TrimSpace(stdout.String()), err
}

func secretValue(ctx context.Context, name, key string) (string, error) {
	secret, err := k8s.kube.CoreV1().Secrets(testNamespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return "", err
	}

	value, ok := secret.Data[key]
	if !ok {
		return "", fmt.Errorf("secret %s has no key %s", name, key)
	}

	rememberSecret(string(value))

	return string(value), nil
}

// readResult turns the outcome of a read into a check result.
func readResult(got string, err error) (bool, string) {
	if err != nil {
		return false, err.Error()
	}

	if got != marker {
		return false, fmt.Sprintf("%q, want %q", got, marker)
	}

	return true, fmt.Sprintf("%q", got)
}

// RabbitMQ: a durable classic queue holding one persistent message.

func rabbitAdmin(ctx context.Context, command ...string) (string, error) {
	user, err := secretValue(ctx, "rabbit-default-user", "username")
	if err != nil {
		return "", err
	}

	pass, err := secretValue(ctx, "rabbit-default-user", "password")
	if err != nil {
		return "", err
	}

	args := append([]string{"rabbitmqadmin", "--non-interactive", "-u", user, "-p", pass}, command...)

	return podExec(ctx, "rabbit-server-0", "rabbitmq", args...)
}

func writeRabbitMQ(ctx context.Context) error {
	// Start from an empty queue. The delete fails when there is no queue yet,
	// which is fine: readRabbitMQ wants exactly one message, so a queue that
	// failed to go would still be caught.
	_, _ = rabbitAdmin(quietly(ctx), "delete", "queue", "--name", "e2e-marker")

	if _, err := rabbitAdmin(ctx, "declare", "queue", "--name", "e2e-marker", "--type", "classic", "--durable", "true"); err != nil {
		return err
	}

	_, err := rabbitAdmin(ctx, "publish", "message", "--routing-key", "e2e-marker", "--payload", marker, "--properties", `{"delivery_mode":2}`)

	return err
}

// readRabbitMQ counts the queue's messages with rabbitmqctl, which reads
// without consuming, so the message is still there for the next check.
func readRabbitMQ(ctx context.Context) (bool, string) {
	out, err := podExec(ctx, "rabbit-server-0", "rabbitmq", "rabbitmqctl", "list_queues", "-q", "--no-table-headers", "name", "messages", "durable")
	if err != nil {
		return false, err.Error()
	}

	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 3 && fields[0] == "e2e-marker" {
			return fields[1] == "1" && fields[2] == "true", fmt.Sprintf("messages=%s durable=%s", fields[1], fields[2])
		}
	}

	return false, "queue e2e-marker not found"
}

// Elasticsearch: one document, indexed with refresh so it is searchable at once.

func elasticCurl(ctx context.Context, method, path, body string) (string, error) {
	pass, err := secretValue(ctx, "search-es-elastic-user", "elastic")
	if err != nil {
		return "", err
	}

	args := []string{"curl", "-sk", "--fail-with-body", "-u", "elastic:" + pass, "-X", method, "https://localhost:9200" + path}
	if body != "" {
		args = append(args, "-H", "Content-Type: application/json", "-d", body)
	}

	return podExec(ctx, "search-es-default-0", "elasticsearch", args...)
}

// writeElasticsearch creates the index with no replicas before writing to it:
// the test cluster has one node, so the default replica could never be placed
// and the cluster would stay yellow, failing the health checks.
func writeElasticsearch(ctx context.Context) error {
	// Start from a fresh index. The delete fails when there is none yet, which is fine.
	_, _ = elasticCurl(quietly(ctx), "DELETE", "/e2e-marker", "")

	if _, err := elasticCurl(ctx, "PUT", "/e2e-marker", `{"settings":{"number_of_replicas":0}}`); err != nil {
		return err
	}

	_, err := elasticCurl(ctx, "PUT", "/e2e-marker/_doc/1?refresh=true", fmt.Sprintf(`{"value":%q}`, marker))

	return err
}

func readElasticsearch(ctx context.Context) (bool, string) {
	out, err := elasticCurl(ctx, "GET", "/e2e-marker/_doc/1", "")
	if err != nil {
		return readResult("", err)
	}

	var doc struct {
		Source struct {
			Value string `json:"value"`
		} `json:"_source"`
	}

	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		return false, "unreadable response: " + out
	}

	return readResult(doc.Source.Value, nil)
}

// Redis: a key written on the master and replicated to the replica. No SAVE is
// forced, so the check relies on the persistence the servers are configured with.

var redisPods = []string{"redis-replication-0", "redis-replication-1"}

func redisCLI(ctx context.Context, pod string, command ...string) (string, error) {
	return podExec(ctx, pod, "redis-replication", append([]string{"redis-cli"}, command...)...)
}

func redisMaster(ctx context.Context) (string, error) {
	for _, pod := range redisPods {
		out, err := redisCLI(ctx, pod, "info", "replication")
		if err == nil && strings.Contains(out, "role:master") {
			return pod, nil
		}
	}

	return "", errors.New("no Redis replication pod reports role:master")
}

func writeRedis(ctx context.Context) error {
	master, err := redisMaster(ctx)
	if err != nil {
		return err
	}

	if _, err := redisCLI(ctx, master, "SET", "e2e:marker", marker); err != nil {
		return err
	}

	// Wait until the replica has the write too, so both pods hold it.
	out, err := redisCLI(ctx, master, "WAIT", "1", "10000")
	if err != nil {
		return err
	}

	if out != "1" {
		return fmt.Errorf("the write reached %s replicas, want 1", out)
	}

	return nil
}

func readRedis(ctx context.Context) (bool, string) {
	var seen []string

	ok := true

	for _, pod := range redisPods {
		got, err := redisCLI(ctx, pod, "GET", "e2e:marker")
		if err != nil {
			got = err.Error()
		}

		if got != marker {
			ok = false
		}

		seen = append(seen, fmt.Sprintf("%s=%q", pod, got))
	}

	return ok, strings.Join(seen, ", ")
}

// sentinelKnowsMaster checks every sentinel points at the pod that is the
// master now, which they must rediscover after both sides were scaled down.
func sentinelKnowsMaster(ctx context.Context) (bool, string) {
	master, err := redisMaster(ctx)
	if err != nil {
		return false, err.Error()
	}

	pod, err := k8s.kube.CoreV1().Pods(testNamespace).Get(ctx, master, metav1.GetOptions{})
	if err != nil {
		return false, err.Error()
	}

	sentinels, err := k8s.kube.CoreV1().Pods(testNamespace).List(ctx, metav1.ListOptions{LabelSelector: "app=redis-sentinel-sentinel"})
	if err != nil {
		return false, err.Error()
	}

	if len(sentinels.Items) == 0 {
		return false, "no sentinel pods"
	}

	ok := true

	var seen []string

	for _, s := range sentinels.Items {
		out, err := podExec(ctx, s.Name, "redis-sentinel-sentinel", "redis-cli", "-p", "26379", "SENTINEL", "get-master-addr-by-name", "myMaster")
		addr := strings.SplitN(out, "\n", 2)[0]

		if err != nil {
			addr = err.Error()
		}

		if addr != pod.Status.PodIP {
			ok = false
		}

		seen = append(seen, fmt.Sprintf("%s→%s", s.Name, addr))
	}

	return ok, fmt.Sprintf("master %s is %s; %s", master, pod.Status.PodIP, strings.Join(seen, ", "))
}

// Postgres: a one-row table in the postgres database.

func psql(ctx context.Context, sql string) (string, error) {
	return podExec(ctx, "pg-1", "postgres", "psql", "-v", "ON_ERROR_STOP=1", "-tAc", sql)
}

func writePostgres(ctx context.Context) error {
	_, err := psql(ctx, fmt.Sprintf(
		"CREATE TABLE IF NOT EXISTS e2e_marker (value text); TRUNCATE e2e_marker; INSERT INTO e2e_marker VALUES ('%s');", marker))

	return err
}

func readPostgres(ctx context.Context) (bool, string) {
	return readResult(psql(ctx, "SELECT value FROM e2e_marker;"))
}

// MongoDB: one document, written with majority and journal acknowledgement.

func mongosh(ctx context.Context, script string) (string, error) {
	pass, err := secretValue(ctx, "mongo-admin-password", "password")
	if err != nil {
		return "", err
	}

	uri := fmt.Sprintf("mongodb://admin:%s@localhost:27017/admin?directConnection=true", pass)

	// mongosh keeps a history folder under $HOME; the pod's HOME is not
	// writable, and the warning it prints would land in the answer.
	return podExec(ctx, "mongo-0", "mongod", "env", "HOME=/tmp", "mongosh", uri, "--quiet", "--eval", script)
}

func writeMongo(ctx context.Context) error {
	_, err := mongosh(ctx, fmt.Sprintf(
		`const c = db.getSiblingDB("e2e").marker; c.deleteMany({}); c.insertOne({value: %q}, {writeConcern: {w: "majority", j: true}})`, marker))

	return err
}

func readMongo(ctx context.Context) (bool, string) {
	return readResult(mongosh(ctx, `const d = db.getSiblingDB("e2e").marker.findOne(); print(d ? d.value : "")`))
}

// requireDataProbesCoverOperators fails if an operator scenario has no data
// probe, so a new operator cannot be added without one.
func requireDataProbesCoverOperators(t *testing.T, scenarios []operatorScenario) {
	t.Helper()

	covered := map[string]bool{}
	for _, p := range dataProbes() {
		covered[p.operator] = true
	}

	for _, op := range scenarios {
		require.Truef(t, covered[op.name], "operator %s has no data probe in data_test.go", op.name)
	}
}
