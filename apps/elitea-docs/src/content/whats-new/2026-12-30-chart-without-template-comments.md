---
date: 2026-12-30
---
## The published Helm chart is smaller

The chart that is published to the registry no longer carries the explanatory comments of its templates. It renders exactly the same manifests, and the release that Helm stores in the cluster is about a sixth smaller, which keeps it well below the 1 MiB that Kubernetes allows for a Secret. The chart in git keeps its comments, and installing from a clone or with Argo CD from git is unchanged.
