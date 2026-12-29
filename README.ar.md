# unprobe

[English](README.md) · **العربية** · [Español](README.es.md)

يجد unprobe الحاويات في Kubernetes التي يعيد فحص liveness الخاص بها تشغيلها مرة بعد مرة، ويقول لماذا أخفق الفحص، ويمنحه وقتًا أطول حيث توافق أنت على ذلك.

فحص liveness الصارم أكثر من اللازم يعيد تشغيل حاوية سليمة. يعرض `kubectl get pod` عندها انهيارًا متكررًا برمز خروج 137 وسبب `Error`، فيبدو كقتل بسبب الذاكرة أو كخلل في البرنامج. أحداث kubelet وحدها تسمّي الفحص، ويحذفها خادم الـ API بعد ساعة. يقرأ unprobe هذه الأحداث ويربطها بالـ pods التي تخصها، ويميّز فحصًا نفد وقته من فحص محق.

هو شقيق الفحوص لكل من [unthrottle](https://github.com/quenchworks/unthrottle) (المعالج) و[unoom](https://github.com/quenchworks/unoom) (الذاكرة) و[unevict](https://github.com/quenchworks/unevict) (القرص)، وجزء من أدوات [QuenchWorks](https://quench-works.com).

## الأسباب

| السبب | كيف يُعرف | الإصلاح إن وافقت |
|---|---|---|
| `slow start` | لم يكن شيء يستمع بعد، وقُتلت الحاوية عند أول فرصة للفحص؛ أو استسلم فحص startup بالطريقة نفسها | إضافة `startupProbe` بالفحص نفسه، أو مضاعفة انتظار الموجود ثلاث مرات |
| `slow answer` | نفد وقت الفحص نفسه | رفع `timeoutSeconds` ثلاث مرات |
| `failing` | جواب بخطأ، أو حاوية كانت تجيب ثم توقفت | لا شيء. قد يكون الفحص محقًا |
| `unknown` | لا تقول الأحداث ذلك بعد | لا شيء |

الصف الثالث هو الأهم. فحص liveness الذي يعيد تشغيل حاوية معطلة يؤدي عمله، لذا لا يغيّر unprobe أبدًا فحصًا لا علاقة لإخفاقه بالوقت. وحين يكون الفحص البطيء لحاوية لها حد للمعالج، تذكر النصيحة ذلك الحد، لأن الخنق يبطئ الفحص أيضًا.

## جرّبه

لا يحتاج `unprobe top` إلى تثبيت أي شيء في العنقود، بل إلى صلاحية سرد الـ pods والأحداث فقط:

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

يحتفظ المشغّل بـ `ProbeReport` واحد لكل حمل عمل، ويتذكر القتل بعد زوال أحداثه:

```bash
helm install unprobe oci://ghcr.io/quenchworks/charts/unprobe -n unprobe-system --create-namespace
kubectl get probereports -A
```

## منح الفحص وقتًا أطول

لا يتغير شيء حتى يوافق حمل العمل:

```bash
kubectl annotate deploy/api unprobe.quench-works.com/widen=true
# لاحقًا، لإعادة القيم الأولى وترك حمل العمل وشأنه:
kubectl annotate deploy/api unprobe.quench-works.com/restore=true
```

يعدّل المشغّل قالب الـ pod في الـ Deployment أو StatefulSet أو DaemonSet، وهذا يعيد تشغيل الـ pods مرة واحدة. يجري الـ `startupProbe` المضاف الفحص نفسه الذي يجريه liveness وينتظر ثلاثة أضعاف المدة، ودقيقة على الأقل؛ وحين ينجح يتابع فحص liveness كما كان. ترتفع `timeoutSeconds` ثلاث مرات في كل خطوة حتى 30 ثانية، ويصل انتظار البدء إلى 10 دقائق على الأكثر. وإن بقيت الحاوية صامتة عند أطول انتظار، فالنصيحة هي مراجعة المنفذ والمسار.

يسبق كل كتابة اختبارٌ للقيمة المقروءة، فإذا غيّر أحدهم الفحص في الأثناء يفشل التعديل بدل أن يكتب فوقه. تُحفظ القيم الأولى في `unprobe.quench-works.com/widened`. والـ pod الأقدم من تغيير ما لا يسبب تغييرًا آخر أبدًا.

وسم Namespace يُدخل كل أحمال العمل فيه التي لا تضبط المفتاح بنفسها؛ والقيمة `widen: "false"` على حمل عمل تُخرجه. و`unprobe.quench-works.com/exclude-containers: istio-proxy` تُبقي حاوية جانبية خارج ذلك. دون الموافقة، يحمل كل تقرير `proposedPatch`: تعديل JSON الذي كان المشغّل سيطبقه. الـ Pod المستقل والـ Job يُبلَّغ عنهما فقط.

لا يجعل unprobe أي فحص أكثر صرامة، ولا يزيل فحصًا وضعته أنت، ولا يغيّر فحص readiness أبدًا.

إن كانت أداة مثل Argo CD أو Flux تدير حمل العمل، فضع التغيير في مصدره أيضًا، وإلا أعادته الأداة إلى ما كان.

## ما قد يفوته

- يرسل kubelet أحداثًا قليلة عن حاوية يتكرر تشغيلها، لذا فإن `KILLS` حد أدنى.
- لا يرى `unprobe top` إلا ما بقي في الأحداث، وهو ساعة واحدة افتراضيًا.
- فحوص readiness خارج النطاق: تُخرج الـ pod من الـ Service ولا تعيد تشغيل شيء.

## الصلاحيات

Deployment واحد، دون وكيل على كل عقدة، ودون ربط مجلدات من المضيف، ودون وصول إلى kubelet. يسرد الـ pods والأحداث، ويقرأ مالكي الـ pods والـ namespaces الخاصة بها، ويكتب تقارير ProbeReport وأحداثه الخاصة، ومع `operator.remediate` يسرد ويعدّل Deployments وStatefulSets وDaemonSets.

## قيم المخطط

| القيمة | الافتراضي | المعنى |
|---|---|---|
| `operator.interval` | `30s` | كل كم تُقرأ الـ pods والأحداث |
| `operator.keep` | `1h` | كم يبقى القتل محسوبًا بعد وقوعه |
| `operator.maxTimeout` | `30s` | أكبر `timeoutSeconds` يُقترح أو يُضبط |
| `operator.maxStartup` | `10m` | أطول مدة قد ينتظرها `startupProbe` |
| `operator.remediate` | `true` | يمنح صلاحيات التعديل للإصلاح الموافق عليه؛ القيمة `false` تُبلّغ وتقترح فقط |

## التطوير

```bash
make help        # كل الأهداف
make check       # gofmt وvet والاختبارات وفحص الثغرات وفحص المخطط
make e2e         # kind: خمسة تطبيقات وأسبابها والإصلاح والاستعادة
make kind-down
```

يوثّق [DESIGN.md](DESIGN.md) سلوك kubelet الذي يقوم عليه unprobe، كما شوهد على Kubernetes v1.37.0.

## الرخصة

[MIT](LICENSE)
