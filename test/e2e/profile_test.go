//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// A profile is one shape of the test environment. The tests are the same for
// every profile; only the number of copies of each service changes. Services
// behave differently with several copies (leader election, quorum, replicas
// catching up), so a downscale is tested both ways.
//
//	E2E_PROFILE=single  one copy of each service (default)
//	E2E_PROFILE=ha      three copies of each service
type profile struct {
	name    string
	envFile string // in testdata

	rabbit        int64 // RabbitmqCluster spec.replicas
	elasticsearch int64 // Elasticsearch nodeSet count
	redis         int64 // RedisReplication spec.clusterSize
	sentinel      int64 // RedisSentinel spec.clusterSize
	postgres      int64 // CloudNativePG Cluster spec.instances
	mongo         int64 // MongoDBCommunity spec.members
}

var profiles = map[string]profile{
	"single": {
		name: "single", envFile: "environment.yaml",
		rabbit: 1, elasticsearch: 1, redis: 2, sentinel: 3, postgres: 1, mongo: 1,
	},
	"ha": {
		name: "ha", envFile: "environment-ha.yaml",
		rabbit: 3, elasticsearch: 3, redis: 3, sentinel: 3, postgres: 3, mongo: 3,
	},
}

// active is the profile this run uses, set by TestMain from E2E_PROFILE.
var active profile

// profileLabel on the test namespace records which profile it was set up
// with: an environment cannot be switched in place, because some operators
// (RabbitMQ among them) refuse to scale a cluster down to fewer nodes.
const profileLabel = "e2e.downscaler/profile"

func selectProfile() error {
	name := os.Getenv("E2E_PROFILE")
	if name == "" {
		name = "single"
	}

	p, ok := profiles[name]
	if !ok {
		names := make([]string, 0, len(profiles))
		for n := range profiles {
			names = append(names, n)
		}

		sort.Strings(names)

		return fmt.Errorf("E2E_PROFILE=%q is not a profile; use one of: %s", name, strings.Join(names, ", "))
	}

	active = p

	return nil
}

// namespaceProfile is the profile the test namespace was set up with, or ""
// when the namespace does not exist or has no label.
func namespaceProfile(ctx context.Context) string {
	ns, err := k8s.kube.CoreV1().Namespaces().Get(ctx, envNamespace, metav1.GetOptions{})
	if err != nil {
		return ""
	}

	return ns.Labels[profileLabel]
}

// prepareNamespace creates the test namespace labelled with the active
// profile, first deleting it if it was set up with another profile.
func prepareNamespace(ctx context.Context) error {
	if was := namespaceProfile(ctx); was != "" && was != active.name {
		progress("the test namespace was set up for profile %q; deleting it to set up %q", was, active.name)

		if err := kubectl("delete", "namespace", envNamespace, "--wait=true", "--timeout=10m"); err != nil {
			return err
		}
	}

	return kubectlApplyStdin(fmt.Sprintf("apiVersion: v1\nkind: Namespace\nmetadata:\n  name: %s\n  labels:\n    %s: %s\n",
		envNamespace, profileLabel, active.name))
}

// checkSkippedSetup refuses E2E_SKIP_SETUP=1 when the namespace was set up
// for another profile, since every count the tests expect would be wrong.
func checkSkippedSetup(ctx context.Context) error {
	if was := namespaceProfile(ctx); was != active.name {
		return fmt.Errorf("E2E_SKIP_SETUP=1, but the test namespace was set up for profile %q, not %q: run once without E2E_SKIP_SETUP",
			was, active.name)
	}

	return nil
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
