#!/usr/bin/env bash
# e2e on kind: the kubelet kills the apps in examples/apps.yaml; `unprobe top` and the operator must name each cause,
# the opted-in slow ones must get more time and stop restarting, the broken ones must stay as they are, and a
# restore must put the first values back. The operator runs with the chart's own rights, through its ServiceAccount.
set -euo pipefail
name=${KIND_CLUSTER:-unprobe-e2e}
export KUBECONFIG=${KUBECONFIG:-$(mktemp)}
clusters=$(kind get clusters)
grep -qx "$name" <<<"$clusters" || kind create cluster --name "$name"
kind export kubeconfig --name "$name" >/dev/null # also when CI created the cluster
[[ $(kubectl config current-context) == "kind-$name" ]] || { echo "not on kind-$name"; exit 1; }
ns=unprobe-e2e
fail=0
bad() { echo "FAIL: $*"; fail=1; }
k() { kubectl -n "$ns" "$@"; }
field() { k get deploy "$1" -o jsonpath="{.spec.template.spec.containers[0].$2}"; }

kubectl apply -f examples/apps.yaml
# every app but slow-start and the timeouts needs 40 s before its first kill
for _ in $(seq 1 60); do
  n=$(k get events --field-selector reason=Killing -o jsonpath='{range .items[*]}{.involvedObject.name}{"\n"}{end}' | sed 's/-[^-]*-[^-]*$//' | sort -u | wc -l)
  [[ $n -ge 5 ]] && break
  sleep 5
done
sleep 5 # let the last killed container end
out=$(bin/unprobe top -n "$ns")
echo "$out"
row() { grep -qE "^$ns +$1-[a-z0-9]+-[a-z0-9]+ +app +liveness +[0-9]+ +[0-9a-z]+ +$2" <<<"$out" || bad "top on $1: want $2"; }
row slow-start 'slow start +add a startupProbe that waits up to 1m0s'
row slow-answer 'slow answer +raise livenessProbe.timeoutSeconds to 3'
row broken 'failing +not a matter of time'
row stopped 'failing +not a matter of time'

helm dependency build charts/unprobe >/dev/null
# the chart's CRD and rights are real; its image is not published yet, so the binary runs here as its ServiceAccount
helm upgrade --install unprobe charts/unprobe -n unprobe-system --create-namespace -f charts/unprobe/ci/e2e-values.yaml >/dev/null
kubectl -n unprobe-system scale deploy unprobe-unprobe-operator --replicas=0 >/dev/null
kubectl wait --for=condition=Established crd/probereports.unprobe.quench-works.com --timeout=60s >/dev/null
sa=$(mktemp)
kubectl config view --raw --minify --flatten > "$sa"
kubectl --kubeconfig "$sa" config set-credentials op --token="$(kubectl -n unprobe-system create token unprobe-unprobe-operator --duration=1h)" >/dev/null
kubectl --kubeconfig "$sa" config set-context --current --user=op >/dev/null
log="${TMPDIR:-/tmp}/unprobe-e2e-operator.log"
KUBECONFIG=$sa bin/unprobe operator --interval 5s > "$log" 2>&1 &
op=$!
trap 'kill $op 2>/dev/null || true; rm -f "$sa"' EXIT
for _ in $(seq 1 36); do
  [[ $(field slow-answer livenessProbe.timeoutSeconds) == 3 && $(field slow-start startupProbe.failureThreshold) == 12 ]] && break
  sleep 5
done
[[ $(field slow-answer livenessProbe.timeoutSeconds) == 3 ]] || bad "slow-answer timeout is $(field slow-answer livenessProbe.timeoutSeconds), want 3"
[[ $(field slow-start startupProbe.failureThreshold) == 12 ]] || bad "slow-start has no startupProbe of 12 periods"
for d in slow-start slow-answer; do k rollout status "deploy/$d" --timeout=180s; done
sleep 90 # six times the 15 s after which both were killed before
k get pr
for d in slow-start slow-answer; do
  r=$(k get pods -l "app=$d" -o jsonpath='{range .items[*]}{.status.containerStatuses[0].restartCount}{"\n"}{end}')
  [[ $r == 0 ]] || bad "$d restarted after the fix: $r"
  [[ $(k get pr "deployment-$d" -o jsonpath='{.status.kills}') == 0 ]] || bad "$d still reports kills"
done
[[ $(field slow-answer livenessProbe.timeoutSeconds) == 3 ]] || bad "slow-answer was widened again"
for d in broken stopped; do
  [[ -z $(field $d startupProbe) && $(field $d livenessProbe.timeoutSeconds) == 1 ]] || bad "$d was changed"
  [[ $(k get pr "deployment-$d" -o jsonpath='{.status.checks[0].cause}') == failing ]] || bad "report on $d"
done
[[ $(field watcher livenessProbe.timeoutSeconds) == 1 ]] || bad "watcher changed without opting in"
[[ $(k get pr deployment-watcher -o jsonpath='{.status.proposedPatch}') == *'"value":3'* ]] || bad "no proposed patch for watcher"
[[ $(k get events --field-selector reason=ProbeWidened --no-headers | wc -l) == 2 ]] || bad "want two ProbeWidened events"

for d in slow-start slow-answer; do k annotate deploy "$d" unprobe.quench-works.com/restore=true >/dev/null; done
for _ in $(seq 1 24); do
  [[ $(field slow-answer livenessProbe.timeoutSeconds) == 1 && -z $(field slow-start startupProbe) ]] && break
  sleep 5
done
[[ $(field slow-answer livenessProbe.timeoutSeconds) == 1 ]] || bad "restore left slow-answer at $(field slow-answer livenessProbe.timeoutSeconds)"
[[ -z $(field slow-start startupProbe) ]] || bad "restore left the startupProbe"
for d in slow-start slow-answer; do
  left=$(k get deploy "$d" -o go-template='{{range $k, $v := .metadata.annotations}}{{$k}}{{"\n"}}{{end}}' | grep '^unprobe\.' || true)
  [[ -z $left ]] || bad "annotations left on $d: $left"
done
if grep '"level":"\(WARN\|ERROR\)"' "$log"; then bad "the operator logged a problem"; fi
[[ $fail == 0 ]] && echo "E2E PASS"
exit $fail
