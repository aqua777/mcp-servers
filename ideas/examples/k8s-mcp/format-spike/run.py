import json, os, re, sys
HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import samples as S

# ---- crude token proxy (relative comparisons only; NOT a real tokenizer) ----
# words ~1 token per 4 letters, digit groups of 3, each punctuation char 1, whitespace run 1.
def tokens(s):
    n = 0
    for m in re.finditer(r"[A-Za-z]+|\d+|\s+|[^\sA-Za-z\d]", s):
        t = m.group()
        if t[0].isalpha(): n += (len(t) + 3) // 4
        elif t[0].isdigit(): n += (len(t) + 2) // 3
        else: n += 1
    return n

# ---- YAML emitter ----
def scal(v):
    if v is None: return "null"
    if v is True: return "true"
    if v is False: return "false"
    if isinstance(v, (int, float)): return str(v)
    s = str(v)
    if s == "" or re.match(r"^[\s\-?:,\[\]{}#&*!|>'\"%@`]", s) or ": " in s or " #" in s or s.endswith(":") \
       or s.lower() in ("true","false","null","yes","no","on","off","~") or re.match(r"^[\d.+-]+$", s):
        return json.dumps(s)
    return s
def yaml(o, ind=0):
    p = "  " * ind; out = []
    if isinstance(o, dict):
        if not o: return [p + "{}"]
        for k, v in o.items():
            if isinstance(v, (dict, list)) and v:
                out.append(f"{p}{k}:"); out += yaml(v, ind + 1)
            else: out.append(f"{p}{k}: " + ("{}" if v == {} else "[]" if v == [] else scal(v)))
    elif isinstance(o, list):
        for v in o:
            if isinstance(v, (dict, list)) and v:
                sub = yaml(v, ind + 1); sub[0] = p + "- " + sub[0].lstrip(); out += sub
            else: out.append(f"{p}- {scal(v)}")
    else: out.append(p + scal(o))
    return out
Y = lambda o: "\n".join(yaml(o)) + "\n"

# ---- cleaner: drops empties/defaults/identifiers an operator rarely needs ----
DROP = {"managedFields","uid","resourceVersion","generation","generateName","observedGeneration","lastProbeTime","containerID","imageID","allocatedResources",
        "hostIPs","podIPs","recursiveReadOnly","user","terminationMessagePath","terminationMessagePolicy","blockOwnerDeletion","controller","images","bootID","machineID",
        "systemUUID","kubeProxyVersion","features","runtimeHandlers","daemonEndpoints","serviceAccount","defaultMode","hugepages-1Gi","hugepages-2Mi"}
DEF = {("dnsPolicy","ClusterFirst"),("enableServiceLinks",True),("preemptionPolicy","PreemptLowerPriority"),("priority",0),("schedulerName","default-scheduler"),
       ("restartPolicy","Always"),("terminationGracePeriodSeconds",30),("successThreshold",1),("scheme","HTTP"),("protocol","TCP"),("apiVersion","v1")}
def clean(o):
    if isinstance(o, dict):
        r = {}
        for k, v in o.items():
            if k in DROP or (isinstance(v, (str, int, bool)) and (k, v) in DEF): continue
            if k == "annotations": v = {a: b for a, b in v.items() if not a.startswith(("scaleops.sh/","karpenter.","alpha.","node.alpha","volumes.k","csi."))}
            if k == "tolerations": v = [t for t in v if not str(t.get("key","")).startswith("node.kubernetes.io/")]
            if k == "volumes": v = [x for x in v if not x["name"].startswith("kube-api-access")]
            if k == "volumeMounts": v = [x for x in v if not x["name"].startswith("kube-api-access")]
            if k == "labels": v = {a: b for a, b in v.items() if not a.startswith(("karpenter.k8s.aws/instance","beta.","failure-domain","topology.","scaleops"))}
            if k == "ownerReferences": v = [{"kind": x["kind"], "name": x["name"]} for x in v]
            c = clean(v)
            if c in (None, {}, [], "") : continue
            r[k] = c
        return r
    if isinstance(o, list): return [x for x in (clean(i) for i in o) if x not in (None, {}, [], "")]
    return o

# ---- curated describe text (what a hand-written renderer would print) ----
def pod_text(d):
    p = d["data"]["object"]; m = p["metadata"]; sp = p["spec"]; st = p["status"]
    L = [f"Pod {m['namespace']}/{m['name']}   (ctx=q-b1-prv-eks-test)",
         f"Owner: {m['ownerReferences'][0]['kind']}/{m['ownerReferences'][0]['name']}   Node: {sp['nodeName'].split('.')[0]}  IP: {st['podIP']}  QoS: {st['qosClass']}  Age: since {m['creationTimestamp']}",
         f"Phase: {st['phase']}   Ready: " + ",".join(f"{c['type']}={c['status']}" for c in st["conditions"] if c["type"] in ("Ready","ContainersReady","PodScheduled")),
         "Labels: " + ",".join(f"{k}={v}" for k, v in m["labels"].items() if k.startswith("app.kubernetes.io")),
         "Containers:"]
    for c, cs in zip(sp["containers"], st["containerStatuses"]):
        state = next(iter(cs["state"])); lt = cs.get("lastState", {}).get("terminated")
        L.append(f"  {c['name']}  image={c['image'].split('/',1)[1]}  ready={cs['ready']} restarts={cs['restartCount']} state={state} since {cs['state'][state]['startedAt']}")
        if lt: L.append(f"    last terminated: {lt['reason']} exit={lt['exitCode']} at {lt['finishedAt']}  -> try k8s_get_logs previous=true")
        L.append(f"    requests: " + " ".join(f"{k}={v}" for k, v in c["resources"]["requests"].items()) + "  limits: none")
        for pn in ("liveness", "readiness"):
            pr = c.get(pn + "Probe")
            if pr: L.append(f"    {pn}: GET :{pr['httpGet']['port']}{pr['httpGet']['path']} every {pr['periodSeconds']}s timeout {pr['timeoutSeconds']}s fail>={pr['failureThreshold']}")
        L.append("    ports: " + ",".join(f"{x['name']}:{x['containerPort']}" for x in c["ports"]) + "  mounts: " + ",".join(f"{v['name']}->{v['mountPath']}" for v in c["volumeMounts"] if not v["name"].startswith("kube-api")))
    L.append("Volumes: " + ", ".join(f"{v['name']}(configMap {v['configMap']['name']})" for v in sp["volumes"] if "configMap" in v))
    L.append("Events: none")
    return "\n".join(L) + "\n"

def node_text(d):
    n = d["data"]["object"]; m = n["metadata"]; st = n["status"]; lb = m["labels"]
    L = [f"Node {m['name']}   (ctx=q-b1-prv-eks-test)",
         f"{lb['node.kubernetes.io/instance-type']}  {lb['topology.kubernetes.io/zone']}  {st['nodeInfo']['osImage']}  kubelet {st['nodeInfo']['kubeletVersion']}  runtime {st['nodeInfo']['containerRuntimeVersion']}",
         f"Provisioner: karpenter nodepool={lb['karpenter.sh/nodepool']} claim={m['ownerReferences'][0]['name']}  pool={lb['qualtrics.com/pool']} workload-type={lb['qualtrics.com/workload-type']}  created {m['creationTimestamp']}",
         f"Capacity: cpu={st['capacity']['cpu']} mem={st['capacity']['memory']} pods={st['capacity']['pods']}   Allocatable: cpu={st['allocatable']['cpu']} mem={st['allocatable']['memory']}",
         "Conditions: " + "  ".join(f"{c['type']}={c['status']}" for c in st["conditions"]) + "   (all healthy)",
         "Taints: none",
         "Events:"]
    for e in d["data"]["events"]: L.append(f"  {e['time'][11:19]}  {e['reason']} x{e['count']}  {e['message']}")
    L.append("(omitted: 38 cached images, 45 labels, 11 annotations; use include=images,labels,annotations)")
    return "\n".join(L) + "\n"

# ---- api_resources ----
API_FILE = os.environ.get("API_RESOURCES_JSON", os.path.join(HERE, "api_resources_sample.json"))
def api_cur(): return open(API_FILE).read()
def api_proposed():
    d = json.loads(api_cur())["data"]["resources"]
    rows = [[r["name"], ",".join(r["shortNames"] or []), (r["group"] + "/" if r["group"] else "") + r["version"], r["kind"]] for r in d if "/" not in r["name"]]
    return S.HDR + "  (namespaced kinds)\n" + S.table(["NAME", "SHORT", "APIVERSION", "KIND"], rows, sep="\t")

dj = lambda o: json.dumps(o, indent=2) + "\n"          # what the server emits today
mj = lambda o: json.dumps(o, separators=(",", ":")) + "\n"

pd = S.pod_describe(); nd = S.node_describe()
results = []
def row(case, name, text): results.append((case, name, len(text.encode()), tokens(text)))

row("pod list (29 rows)", "A current JSON (envelope+UID+Owners)", dj(S.pods_current()))
row("pod list (29 rows)", "B minified JSON", mj(S.pods_current()))
row("pod list (29 rows)", "C current format=text", S.pods_text_current())
row("pod list (29 rows)", "D proposed: TSV, no <none> cols, short node", S.pods_proposed())

row("warning events (22)", "A current JSON", dj(S.events_current()))
row("warning events (22)", "B minified JSON", mj(S.events_current()))
row("warning events (22)", "C current format=text", S.events_text_current())
row("warning events (22)", "D proposed: grouped, TSV, by count", S.events_proposed())

row("pod describe", "A current JSON", dj(pd))
row("pod describe", "B minified JSON", mj(pd))
row("pod describe", "C YAML (uncleaned)", Y(pd["data"]))
row("pod describe", "D YAML cleaned", Y(clean(pd["data"])))
row("pod describe", "E curated describe text", pod_text(pd))

row("node describe", "A current JSON", dj(nd))
row("node describe", "B minified JSON", mj(nd))
row("node describe", "C YAML (uncleaned)", Y(nd["data"]))
row("node describe", "D YAML cleaned (no images)", Y(clean(nd["data"])))
row("node describe", "E curated describe text", node_text(nd))

row("api_resources (namespaced)", "A current JSON (real, 73KB)", api_cur())
row("api_resources (namespaced)", "D proposed: TSV, no verbs, no subresources", api_proposed())

case = None
for c, n, b, t in results:
    if c != case:
        base = (b, t); print(f"\n== {c} =="); case = c
        print(f"{'variant':46} {'bytes':>8} {'~tokens':>8} {'vs A':>6}")
    print(f"{n:46} {b:8d} {t:8d} {t*100//base[1]:5d}%")

# dump a few outputs for eyeballing
OUT = os.environ.get("SPIKE_OUT", os.path.join(os.environ.get("TMPDIR", "/tmp"), "k8s-format-spike-out"))
os.makedirs(OUT, exist_ok=True)
for fn, txt in [("pods_proposed.txt", S.pods_proposed()), ("events_proposed.txt", S.events_proposed()), ("pod_describe_yaml_clean.yaml", Y(clean(pd["data"]))),
                ("pod_describe_text.txt", pod_text(pd)), ("node_describe_text.txt", node_text(nd)), ("node_describe_yaml_clean.yaml", Y(clean(nd["data"])))]:
    open(os.path.join(OUT, fn), "w").write(txt)
