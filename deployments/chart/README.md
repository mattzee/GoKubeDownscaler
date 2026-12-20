# Go Kubernetes Downscaler - Helm Chart

This is the official Helm Chart for the `GoKubeDownscaler`, a controller that automatically scales Kubernetes
workloads down to zero during inactive periods to optimize cloud costs.

You need Helm 3 and a Kubernetes cluster running 1.30 or later.

## Installation

Install the chart from the GitHub registry:

```bash
helm upgrade -i go-kube-downscaler oci://ghcr.io/caas-team/charts/go-kube-downscaler \
  --namespace kube-downscaler --create-namespace
```

Or add the Helm repository first:

```bash
helm repo add caas-team https://caas-team.github.io/helm-charts/
helm install go-kube-downscaler caas-team/go-kube-downscaler --namespace kube-downscaler --create-namespace
```

After the install, the chart prints how to check that the downscaler is running.
It doesn't scale anything until you set a schedule, either with the `downscaler/uptime` and similar annotations
or with `DEFAULT_UPTIME` in `configMap.extraConfig`.

## What The Chart Installs

- The downscaler Deployment, with a ClusterRole, or a Role per namespace when you set `constrainedNamespaces`.
- The `DownscalePolicy` CustomResourceDefinition from `crds/`, on the first install.
- Optionally the admission webhook (`webhookController.enabled`), which checks workloads as they are created and updated.

The chart doesn't need cluster-admin.
The [permissions page](https://kube-downscaler.io/docs/helm-chart/permissions) lists every object it creates
and the rights the installer needs for each mode.

## Values You'll Most Likely Change

| Value                       | Default         | What it does                                                                     |
| --------------------------- | --------------- | -------------------------------------------------------------------------------- |
| `includedResources`         | `[deployments]` | Kinds of workloads the downscaler scales                                         |
| `excludedNamespaces`        | `[]`            | Namespaces it never touches. Empty means `kube-system` and the release namespace |
| `constrainedNamespaces`     | `[]`            | Limit the downscaler to these namespaces, with namespaced Roles only             |
| `configMap.extraConfig`     | `""`            | Extra settings, such as `DEFAULT_UPTIME` or `DOWNSCALE_PERIOD`                   |
| `arguments`                 | `[]`            | Flags for both the downscaler and the webhook, such as `--dry-run=true`          |
| `extraArguments`            | `[]`            | Flags for the downscaler only, such as `--interval=60s`                          |
| `downscalePolicy.enabled`   | `false`         | Let teams set schedules with `DownscalePolicy` objects                           |
| `webhookController.enabled` | `false`         | Deploy the admission webhook                                                     |
| `metrics.enabled`           | `false`         | Expose Prometheus metrics                                                        |
| `logging.json`              | `false`         | Write JSON logs                                                                  |

Every value is documented on the [Helm chart pages](https://kube-downscaler.io/docs/helm-chart) of the website,
and `values.schema.json` rejects misspelled keys.

## Upgrading

Helm never updates CRDs after the first install.
Apply the files in `crds/` before upgrading, let Argo CD or Flux manage them, or turn on `crds.upgradeJob.enabled`.

The chart's selectors use the `application` label and stay the same across upgrades.
