#!/usr/bin/env bash
# List everything Arcology could leave behind on the cluster: its namespaces, its CRDs and any
# cluster-scoped RBAC objects with its name prefix. Used to prove that `make undeploy` is clean:
# run it before `make deploy` and after `make undeploy` and compare the output.
#
# Prints one object per line, sorted, so the two outputs can be diffed.
set -uo pipefail

{
  kubectl get namespaces -o name 2>/dev/null | grep -E 'namespace/arcology-'
  kubectl get crd -o name 2>/dev/null | grep -E 'arcology\.skeptomai\.com'
  kubectl get clusterroles -o name 2>/dev/null | grep -E 'clusterrole\.rbac\.authorization\.k8s\.io/arcology-'
  kubectl get clusterrolebindings -o name 2>/dev/null | grep -E 'clusterrolebinding\.rbac\.authorization\.k8s\.io/arcology-'
} | sort || true
