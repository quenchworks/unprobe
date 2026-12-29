# unprobe

[English](README.md) · [العربية](README.ar.md) · **Español**

unprobe encuentra los contenedores de Kubernetes que su propia sonda de liveness reinicia una y otra vez, dice por qué falló la sonda y, donde tú lo autorizas, le da más tiempo.

Una sonda de liveness demasiado estricta reinicia un contenedor sano. `kubectl get pod` muestra entonces un bucle de caídas con código de salida 137 y motivo `Error`, que parece una muerte por memoria o un fallo del programa. Solo los eventos del kubelet nombran la sonda, y el API server los borra al cabo de una hora. unprobe lee esos eventos, los une con sus pods y distingue una sonda que se quedó sin tiempo de una sonda que tiene razón.

Es el hermano de sondas de [unthrottle](https://github.com/quenchworks/unthrottle) (CPU), [unoom](https://github.com/quenchworks/unoom) (memoria) y [unevict](https://github.com/quenchworks/unevict) (disco), y parte de las herramientas de [QuenchWorks](https://quench-works.com).

## Causas

| Causa | Cómo se reconoce | Arreglo, si lo autorizas |
|---|---|---|
| `slow start` | Nada escuchaba todavía y el contenedor murió en la primera oportunidad de la sonda; o su sonda de startup se rindió del mismo modo | Añadir una `startupProbe` con la misma comprobación, o triplicar la espera de la que ya hay |
| `slow answer` | La propia comprobación se quedó sin tiempo | Triplicar `timeoutSeconds` |
| `failing` | Una respuesta de error, o un contenedor que respondía y dejó de hacerlo | Ninguno. La sonda bien puede tener razón |
| `unknown` | Los eventos aún no lo dicen | Ninguno |

La tercera fila es la que más importa. Una sonda de liveness que reinicia un contenedor roto hace su trabajo, así que unprobe nunca cambia una sonda cuyos fallos no son de tiempo. Cuando la comprobación lenta es de un contenedor con límite de CPU, el consejo nombra ese límite, porque el throttling también vuelve lenta una comprobación.

## Probarlo

`unprobe top` no necesita nada instalado en el clúster, solo permiso para listar pods y eventos:

```bash
go install github.com/quenchworks/unprobe/src/cmd/unprobe@latest
unprobe top
```

```
NAMESPACE    POD                          CONTAINER  PROBE     KILLS  LAST  CAUSE        ADVICE
unprobe-e2e  slow-answer-d8d867699-chj6n  app        liveness  3      4s    slow answer  raise livenessProbe.timeoutSeconds to 3
unprobe-e2e  slow-start-5d87689bdb-bw8gs  app        liveness  3      5s    slow start   add a startupProbe that waits up to 1m0s
unprobe-e2e  watcher-7865cd8dd5-qhsv5     app        liveness  3      9s    slow answer  raise livenessProbe.timeoutSeconds to 3
unprobe-e2e  broken-d4d98d9b9-qz2fp       app        liveness  1      10s   failing      not a matter of time: read the container's log
unprobe-e2e  stopped-85778bbbb5-j65np     app        liveness  1      10s   failing      not a matter of time: read the container's log
```

El operador mantiene un `ProbeReport` por carga de trabajo y recuerda una muerte cuando sus eventos ya no están:

```bash
helm install unprobe oci://ghcr.io/quenchworks/charts/unprobe -n unprobe-system --create-namespace
kubectl get probereports -A
```

## Dar más tiempo a una sonda

Nada cambia hasta que una carga de trabajo lo autoriza:

```bash
kubectl annotate deploy/api unprobe.quench-works.com/widen=true
# más tarde, para devolver los primeros valores y dejar la carga en paz:
kubectl annotate deploy/api unprobe.quench-works.com/restore=true
```

El operador modifica la plantilla de pod de un Deployment, StatefulSet o DaemonSet, lo que reinicia sus pods una vez. La `startupProbe` añadida hace la misma comprobación que la de liveness y espera el triple, un minuto como mínimo; cuando pasa, la de liveness sigue sin cambios. `timeoutSeconds` se triplica en cada paso, hasta 30 segundos, y la espera de arranque llega como máximo a 10 minutos. Si un contenedor sigue mudo con la espera más larga, el consejo es revisar el puerto y la ruta.

Antes de cada escritura se comprueba el valor leído, así que una sonda que alguien cambió entretanto hace fallar el parche en lugar de quedar sobrescrita. Los primeros valores se guardan en `unprobe.quench-works.com/widened`. Un pod anterior a un cambio nunca provoca otro.

Anotar un Namespace autoriza todas sus cargas de trabajo que no fijen la clave por sí mismas; `widen: "false"` en una carga la excluye. `unprobe.quench-works.com/exclude-containers: istio-proxy` deja fuera un sidecar. Sin autorización, cada informe lleva `proposedPatch`, el parche JSON que el operador aplicaría. De un Pod suelto o un Job solo se informa.

unprobe nunca hace más estricta una sonda, nunca quita una tuya y nunca cambia una sonda de readiness.

Si una herramienta como Argo CD o Flux gestiona la carga de trabajo, lleva el cambio también a su origen; si no, allí se revertirá.

## Lo que puede escapársele

- El kubelet envía pocos eventos sobre un contenedor que se reinicia sin parar, así que `KILLS` es un mínimo.
- `unprobe top` solo ve lo que aún guardan los eventos, una hora por defecto.
- Las sondas de readiness quedan fuera: sacan un pod de un Service y no reinician nada.

## Permisos

Un Deployment, sin agente por nodo, sin montajes del host y sin acceso al kubelet. Lista pods y eventos, lee los dueños de los pods y sus namespaces, escribe sus propios ProbeReports y eventos y, con `operator.remediate`, lista y modifica Deployments, StatefulSets y DaemonSets.

## Valores del chart

| Valor | Por defecto | Significado |
|---|---|---|
| `operator.interval` | `30s` | Cada cuánto se leen los pods y los eventos |
| `operator.keep` | `1h` | Cuánto tiempo cuenta una muerte |
| `operator.maxTimeout` | `30s` | El mayor `timeoutSeconds` que se sugiere o se pone |
| `operator.maxStartup` | `10m` | Lo máximo que puede esperar una `startupProbe` |
| `operator.remediate` | `true` | Da permisos de modificación para el arreglo autorizado; `false` solo informa y propone |

## Desarrollo

```bash
make help        # todos los objetivos
make check       # gofmt, vet, pruebas, análisis de CVE, lint del chart
make e2e         # kind: cinco aplicaciones, sus causas, el arreglo, la vuelta atrás
make kind-down
```

[DESIGN.md](DESIGN.md) recoge el comportamiento del kubelet en que se basa unprobe, visto en Kubernetes v1.37.0.

## Licencia

[MIT](LICENSE)
