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

// A profile is one shape of the test namespace. The tests are the same for
// every profile; only the number of copies of each service changes. Services
// behave differently with several copies (leader election, quorum, replicas
// catching up), so a downscale is tested both ways.
//
//	E2E_PROFILE=single  one copy of each service (default)
//	E2E_PROFILE=ha      three copies of each service
type profile struct {
	name          string
	namespaceFile string // in testdata

	rabbit        int64 // RabbitmqCluster spec.replicas
	elasticsearch int64 // Elasticsearch nodeSet count
	redis         int64 // RedisReplication spec.clusterSize
	sentinel      int64 // RedisSentinel spec.clusterSize
	postgres      int64 // CloudNativePG Cluster spec.instances
	mongo         int64 // MongoDBCommunity spec.members
}

var profiles = map[string]profile{
	"single": {
		name: "single", namespaceFile: "namespace.yaml",
		rabbit: 1, elasticsearch: 1, redis: 2, sentinel: 3, postgres: 1, mongo: 1,
	},
	"ha": {
		name: "ha", namespaceFile: "namespace-ha.yaml",
		rabbit: 3, elasticsearch: 3, redis: 3, sentinel: 3, postgres: 3, mongo: 3,
	},
}

// active is the profile this run uses, set by TestMain from E2E_PROFILE.
var active profile

// profileLabel on the test namespace records which profile it was set up
// with: a test namespace cannot be switched in place, because some operators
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
	ns, err := k8s.kube.CoreV1().Namespaces().Get(ctx, testNamespace, metav1.GetOptions{})
	if err != nil {
		return ""
	}

	return ns.Labels[profileLabel]
}

// prepareNamespace creates the test namespace labeled with the active
// profile, first deleting it if it was set up with another profile.
func prepareNamespace(ctx context.Context) error {
	if err := waitForNamespaceDeletion(ctx); err != nil {
		return err
	}

	if was := namespaceProfile(ctx); was != "" && was != active.name {
		// The namespace stays, with the downscaler's permissions in it; only the
		// services and their storage go, since some operators (RabbitMQ among
		// them) refuse to shrink a cluster in place.
		progress("the test namespace was set up for profile %q; removing its services to set up %q", was, active.name)

		if err := removeServices(ctx, profiles[was].namespaceFile); err != nil {
			return err
		}
	}

	return applyString(ctx, fmt.Sprintf("apiVersion: v1\nkind: Namespace\nmetadata:\n  name: %s\n  labels:\n    %s: %s\n",
		testNamespace, profileLabel, active.name))
}

// waitForNamespaceDeletion waits for the test namespace to finish going when
// something has already started deleting it. Applying it meanwhile reports
// "unchanged", and the later steps then fail with "namespace not found".
func waitForNamespaceDeletion(ctx context.Context) error {
	ns, err := k8s.kube.CoreV1().Namespaces().Get(ctx, testNamespace, metav1.GetOptions{})
	if err != nil || ns.DeletionTimestamp == nil {
		return nil //nolint:nilerr // a missing namespace is created by the next step
	}

	progress("the test namespace is being deleted; waiting for that to finish before creating it again")

	return waitForNamespaceGone(ctx, testNamespace)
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
