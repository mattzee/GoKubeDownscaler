# Custom Resource Definitions

This directory holds the two custom resources of the GoKubeDownscaler.
Both are in the `kube-downscaler.io/v1alpha1` API, and Helm installs them from here.

| Kind                | Short name | Scope      | Who writes it                 | What it does                                                      |
| ------------------- | ---------- | ---------- | ----------------------------- | ----------------------------------------------------------------- |
| `DownscaleResource` | `dsr`      | Cluster    | Platform engineers            | Teaches the downscaler how to scale an operator's custom resource |
| `DownscalePolicy`   | `dsp`      | Namespaced | Teams, in their own namespace | Sets schedules and other scaling values for workloads             |

This guide is for the platform engineer who installs and runs the downscaler.
The full reference lives on the website:
[Workload Types](../../../website/content/docs/2%20-%20downscaler/3%20-%20Workload%20Types.mdx#downscaleresources),
[DownscalePolicy Scope](../../../website/content/docs/2%20-%20downscaler/0%20-%20scopes/4%20-%20DownscalePolicy%20Scope.mdx)
and the [`downscaleResources`](../../../website/content/docs/3%20-%20helm-chart/2%20-%20values/a29%20-%20downscaleResources.mdx)
and [`downscalePolicy`](../../../website/content/docs/3%20-%20helm-chart/2%20-%20values/a25%20-%20downscalePolicy.mdx) values.

## DownscaleResource

The downscaler has scalers built in for many kinds, such as Deployments, StatefulSets, CNPG clusters and Strimzi.
For an operator it doesn't know, you describe the operator's custom resource in a DownscaleResource.
That covers operators that have a replica count, or an annotation that pauses them.
You don't need to change any code or release a new image.

The name of a DownscaleResource is the name you put in `includedResources`.
By convention it is the plural of the custom resource, for example `rabbitmqclusters`.

### Before You Write One

Check these first:

1. **Is the kind built in?**
   CNPG, MongoDBCommunity, MariaDB, Zalando Postgres, Strimzi, Flux, Kruise, Argo Rollouts and the core kinds are built in.
   Add them to `includedResources` and you're done.
   A DownscaleResource that uses a built-in name, or a built-in group and kind, is rejected with reason `BuiltIn`.
2. **What turns it off?**
   Look for one value the operator honours.
   It's either an integer count, such as `spec.replicas`, or an annotation that stops the operator reconciling.
3. **Do pods keep running after that?**
   Some operators stop managing their pods when paused but leave them up.
   Elastic Cloud on Kubernetes (ECK) and the OpsTree Redis operator both do this.
   You need `children` for those, so the downscaler scales the pods' StatefulSets or Deployments itself.
4. **Does the CRD allow 0?**
   Some CRDs or their admission webhooks refuse a count of 0.
   Then set `replicas.minimum`, and let a child take the last pods down if you need to reach 0.
5. **What happens on wake?**
   Read the operator's docs for how it recovers.
   A database that rebuilds or re-elects a leader can take minutes to be ready.

### The Two Shapes

A DownscaleResource sets either `replicas`, or `suspend` and `resume` together.
The API server rejects one that sets both shapes, or only one of `suspend` and `resume`.

**Replica-shaped.**
The downscaler writes the downscale replicas to the field at `replicas.path`.
It keeps the original count in the `downscaler/original-replicas` annotation and writes it back on wake, as it does for a Deployment.

```yaml
apiVersion: kube-downscaler.io/v1alpha1
kind: DownscaleResource
metadata:
  name: rabbitmqclusters
spec:
  group: rabbitmq.com
  version: v1beta1
  kind: RabbitmqCluster
  replicas:
    path: spec.replicas
  savings:
    requestsPath: spec.resources.requests
```

**Suspend-shaped.**
The downscaler sets one annotation to the `suspend` value on downscale and to the `resume` value on wake.
Both must use the same annotation key, and each sets exactly one annotation.
A resource without the annotation counts as running.

```yaml
apiVersion: kube-downscaler.io/v1alpha1
kind: DownscaleResource
metadata:
  name: elasticsearches
spec:
  group: elasticsearch.k8s.elastic.co
  version: v1
  kind: Elasticsearch
  suspend:
    setAnnotations:
      eck.k8s.elastic.co/pause-orchestration: "true"
  resume:
    setAnnotations:
      eck.k8s.elastic.co/pause-orchestration: "false"
  children:
    - kind: StatefulSet
      match: labelEqualsName
      label: elasticsearch.k8s.elastic.co/cluster-name
  savings:
    groupsPath: spec.nodeSets
    countPath: count
    containersPath: podTemplate.spec.containers
```

Pausing ECK leaves the Elasticsearch pods running, so this example scales the node-set StatefulSets as children.
ECK brings them back once orchestration resumes.

### Children

Children are StatefulSets or Deployments that the downscaler scales together with the custom resource.
They are always scaled, whatever `downscaler/scale-children` says.
There are two ways to find them:

- `match: ownerReference` finds workloads with an owner reference to the custom resource.
- `match: labelEqualsName` finds workloads whose `label` equals the custom resource's name.

Use children only when the operator really leaves pods running.
If the operator still manages a workload, scaling it yourself fights the operator.
The operator scales it back up, and the two keep undoing each other.
That's why the Redis examples pause the operator with `skip-reconcile` instead of changing `spec.clusterSize`.

### Savings

The `savings` fields tell the saved-resources metric where the pod requests are.
They're optional.
Without them the metric reports 0 for that kind, and scaling still works.

- `requestsPath` points at a requests map for one pod, and `containersPath` at a container list whose requests are summed.
  Set one of them.
- `countPath` is the number of pods, and defaults to 1.
  `groupsPath` is a list of pod groups, such as ECK node sets.
  The other paths are then read relative to each item, and the results are summed.
  These two are for suspend-shaped kinds only.
  Replica-shaped kinds multiply by the change in replicas.

### Installing a DownscaleResource

There are two ways to install one, and they differ in who writes the RBAC.

**With the chart.**
Add an entry under `downscaleResources`.
The key becomes the name, and the value is the `spec`.
For every entry that is also in `includedResources`, the chart adds RBAC for the custom resource and the webhook rules.
Ready-made entries for RabbitMQ, Elasticsearch and both OpsTree Redis kinds are in
[`examples/downscale-resources.yaml`](../examples/downscale-resources.yaml).

```yaml
includedResources:
  - deployments
  - statefulsets
  - rabbitmqclusters

downscaleResources:
  rabbitmqclusters:
    group: rabbitmq.com
    version: v1beta1
    kind: RabbitmqCluster
    replicas:
      path: spec.replicas
```

```bash
helm upgrade --install kube-downscaler <chart> -f values.yaml -f examples/downscale-resources.yaml
```

Set a key to `null` to drop one of the examples.

**Yourself, with kubectl or GitOps.**
Do this when more than one downscaler runs in the cluster, for example one per team with `constrainedNamespaces`.
DownscaleResources are cluster-wide, so two releases can't both create the same one through the chart.
Apply the DownscaleResource, and give the downscaler access to the custom resource.
Do that with a ClusterRole labelled `kube-downscaler.io/aggregate-to-downscaler: "true"`.
Kubernetes merges its rules into the chart's aggregated ClusterRole.

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: downscaler-rabbitmq
  labels:
    kube-downscaler.io/aggregate-to-downscaler: "true"
rules:
  - apiGroups: [rabbitmq.com]
    resources: [rabbitmqclusters]
    verbs: [get, list, update]
```

If the DownscaleResource has children, the downscaler also needs `get`, `list` and `update` on those StatefulSets or Deployments.
It has that already if `statefulsets` or `deployments` is in `includedResources`.
The chart's webhook rules only cover the DownscaleResources the chart creates.

Either way, add the name to `includedResources`.
A DownscaleResource that isn't included exists, but nothing is scaled.

### Checking It Works

The downscaler reads DownscaleResources before every scan, and the webhook reads them every 30 seconds.
You don't need to restart anything.

```bash
kubectl get dsr
```

```text
NAME               GROUP                          KIND             VALID   AGE
elasticsearches    elasticsearch.k8s.elastic.co   Elasticsearch    True    2m
rabbitmqclusters   rabbitmq.com                   RabbitmqCluster  True    2m
```

`Valid` is `True` with reason `Registered` when the downscaler uses it.
When it's `False`, `kubectl describe dsr <name>` shows the reason and a message:

| Reason        | Meaning                                                                        | What to do                                      |
| ------------- | ------------------------------------------------------------------------------ | ----------------------------------------------- |
| `InvalidSpec` | A field is wrong, for example suspend and resume set different annotation keys | Fix the field named in the message              |
| `BuiltIn`     | The name, or the group and kind, belongs to a built-in kind                    | Delete it and include the built-in name instead |
| `Duplicate`   | Another DownscaleResource, earlier by name, has the same group and kind        | Keep one of them                                |

The downscaler log shows the result of each read:

- `registered downscale resources` lists the ones in use.
- `downscale resource not used` names one that was skipped, and why.
- `included resources are neither built in nor defined by a downscale resource, skipping them` means a name in `includedResources` matches nothing.
  This is usually a typo, or a DownscaleResource that wasn't applied.

Then test a real downscale and wake in a namespace you can afford to break:

```bash
kubectl annotate namespace test-ns downscaler/force-downtime=true
kubectl get rabbitmqcluster,statefulset -n test-ns -w

kubectl annotate namespace test-ns downscaler/force-downtime- downscaler/force-uptime=true
kubectl get rabbitmqcluster,statefulset,pods -n test-ns -w

kubectl annotate namespace test-ns downscaler/force-uptime-
```

Check that the pods are gone after the downscale, and not just the custom resource's count.
After the wake, check that the application really works, not only that the pods are running.
To see what would change without changing it, run a second release with `--dry-run` first.

### What to Watch Out For

- **Data.**
  Scaling a database to 0 relies on the operator keeping its volumes.
  Most do, but check the operator's docs before you trust it with data you need.
- **Fights with the operator.**
  If the operator keeps reconciling, it puts back whatever the downscaler changed.
  Prefer the operator's own pause or hibernate switch.
- **Annotation spelling.**
  Use the key exactly as the operator checks it in code.
  The OpsTree operator only reads its `skip-reconcile` key in lowercase, though its docs spell it in camel case.
- **Wake time.**
  The downscaler restores the count or the annotation at once, but the operator may take minutes to have a working service.
  Leave time for that in your uptime schedule.
- **Version changes.**
  `version` must be one the operator's CRD serves.
  When an operator drops an API version, update the DownscaleResource along with it.
- **Two downscalers.**
  Every downscaler that includes a DownscaleResource uses it.
  Keep their namespaces apart with `constrainedNamespaces` or `--exclude-namespaces`.
- **Alpha API.**
  `v1alpha1` can still change between releases.
  Read the release notes before you upgrade.

## DownscalePolicy

A DownscalePolicy lets a team set an uptime schedule and other scaling values for workloads in their own namespace.
They don't need rights on the Namespace object, and access goes through normal Kubernetes RBAC.
It is off by default.
Turn it on with `downscalePolicy.enabled: true`.
Set `downscalePolicy.aggregateToDefaultRoles: true` if every namespace admin and editor should be able to write policies.

```yaml
apiVersion: kube-downscaler.io/v1alpha1
kind: DownscalePolicy
metadata:
  name: office-hours
  namespace: team-a
spec:
  selector:
    matchLabels:
      tier: backend
  uptime: "Mon-Fri 08:00-19:00 Europe/Paris"
```

Watch out for these:

- A policy is above the namespace annotations.
  A policy that sets `exclude`, `forceUptime` or `forceDowntime` decides that value for its workloads, even outside its time spans.
  To exclude a whole namespace regardless of policies, use `downscaler/exclude-until` or `--exclude-namespaces`.
- When two policies match the same workload, the oldest one wins.
  The other gets `Accepted=False` with reason `Conflicted`.
- A policy only matches kinds in `includedResources`.

## Upgrading the CRDs

Helm installs CRDs from this directory on the first install only.
`helm upgrade` doesn't update them and `helm uninstall` doesn't delete them.
After upgrading the chart, apply the CRDs from the same chart version:

```bash
kubectl apply --server-side -f deployments/chart/crds/
```

Deleting a CRD deletes every resource of that kind in the cluster.
Don't remove these CRDs while any DownscaleResources or DownscalePolicies are in use.
