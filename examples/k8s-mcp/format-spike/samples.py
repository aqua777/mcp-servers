# Samples reconstructed from the real k8s-mcp responses of 2026-12-10 (platform-infrastructure,
# q-b1-prv-eks-test). UIDs / digests are synthetic (same length as real ones).
import uuid, random, json
random.seed(7)
def U(): return str(uuid.UUID(int=random.getrandbits(128)))
def D(): return "sha256:%064x" % random.getrandbits(256)

ENV = {"context": "q-b1-prv-eks-test", "cluster": "q-b1-prv-eks-test-proxy", "namespace": "platform-infrastructure"}
NS = "platform-infrastructure"
SFX = ".us-west-2.compute.internal"

# ---------------- pod list ----------------
# (name, ready, status, restarts, age, ip, node, ownerKind, ownerName)
n1 = "ip-10-5-217-182"
pods = [
 ("adastra-canary-ping-29948700-r72vx","0/2","Completed","0","26m","10.5.213.19",n1,"Job","adastra-canary-ping-29948700"),
 ("adastra-canary-ping-29948700-tppgq","0/2","Completed","0","19m","10.5.223.182",n1,"Job","adastra-canary-ping-29948700"),
 ("adastra-canary-ping-29948700-wzxgx","0/2","Completed","0","13m","10.5.218.123",n1,"Job","adastra-canary-ping-29948700"),
 ("adastra-canary-ping-29948718-9rlht","2/2","Running","0","87s","10.5.213.19",n1,"Job","adastra-canary-ping-29948718"),
 ("adastra-canary-ping-29948718-bxtdn","0/2","Completed","0","7m50s","10.5.213.19",n1,"Job","adastra-canary-ping-29948718"),
 ("adastra-canary-pong-29948697-7r9bd","0/2","Completed","0","29m","10.5.208.40",n1,"Job","adastra-canary-pong-29948697"),
 ("adastra-canary-pong-29948697-879wg","0/2","Completed","0","22m","10.5.211.49",n1,"Job","adastra-canary-pong-29948697"),
 ("adastra-canary-pong-29948697-znsqn","0/2","Completed","0","15m","10.5.211.49",n1,"Job","adastra-canary-pong-29948697"),
 ("adastra-canary-pong-29948717-b69mm","2/2","Running","0","2m17s","10.5.223.182",n1,"Job","adastra-canary-pong-29948717"),
 ("adastra-canary-pong-29948717-zw4qq","0/2","Completed","0","9m1s","10.5.212.173",n1,"Job","adastra-canary-pong-29948717"),
 ("adastra-test-78b6695f44-bzkd2","2/2","Running","0","7h37m","10.5.204.144","ip-10-5-204-50","ReplicaSet","adastra-test-78b6695f44"),
 ("adastra-test-78b6695f44-wcsh2","2/2","Running","0","2d16h","10.5.170.45","ip-10-5-171-13","ReplicaSet","adastra-test-78b6695f44"),
 ("adastra-test-78b6695f44-xmrcd","2/2","Running","0","13h","10.5.212.153","ip-10-5-209-247","ReplicaSet","adastra-test-78b6695f44"),
 ("cert-scanner-76759fdd48-nsh45","1/1","Running","2 (47h ago)","2d16h","10.5.198.24","ip-10-5-130-134","ReplicaSet","cert-scanner-76759fdd48"),
 ("keepalive-test-7dd58bc6d8-kjtsj","1/1","Running","0","2d16h","10.5.175.40","ip-10-5-93-17","ReplicaSet","keepalive-test-7dd58bc6d8"),
 ("keepalive-test-7dd58bc6d8-kptxd","1/1","Running","0","2d17h","10.5.139.190","ip-10-5-216-241","ReplicaSet","keepalive-test-7dd58bc6d8"),
 ("keepalive-test-7dd58bc6d8-skct7","1/1","Running","0","2d15h","10.5.133.80","ip-10-5-132-218","ReplicaSet","keepalive-test-7dd58bc6d8"),
 ("stargate-demo-apps-54f88998b6-8t6kr","5/5","Running","0","4h37m","10.5.159.34","ip-10-5-130-134","ReplicaSet","stargate-demo-apps-54f88998b6"),
 ("stargate-demo-apps-pci-bb7746646-phdtf","2/2","Running","0","4h37m","10.6.64.230","ip-10-6-69-4","ReplicaSet","stargate-demo-apps-pci-bb7746646"),
 ("stargate-demo-apps-pci-bb7746646-ppxsf","2/2","Running","0","4h37m","10.6.64.142","ip-10-6-69-4","ReplicaSet","stargate-demo-apps-pci-bb7746646"),
 ("stargate-dev-7748687c9-cwfpm","7/7","Running","0","4h35m","10.5.194.39","ip-10-5-204-55","ReplicaSet","stargate-dev-7748687c9"),
 ("stargate-dev-7748687c9-q92kn","7/7","Running","0","4h37m","10.5.213.15","ip-10-5-216-130","ReplicaSet","stargate-dev-7748687c9"),
 ("stargate-ping-75c7c757cd-2hf2l","4/4","Running","0","4h37m","10.5.128.16","ip-10-5-130-134","ReplicaSet","stargate-ping-75c7c757cd"),
 ("stargate-ping-75c7c757cd-r8ntw","4/4","Running","0","4h37m","10.5.142.21","ip-10-5-208-12","ReplicaSet","stargate-ping-75c7c757cd"),
 ("stargate-xds-dev-6bbd5448c-bjtcp","2/2","Running","0","24h","10.5.207.211","ip-10-5-130-134","ReplicaSet","stargate-xds-dev-6bbd5448c"),
 ("stargate-xds-dev-6bbd5448c-kgfjg","2/2","Running","0","9h","10.5.174.10","ip-10-5-93-17","ReplicaSet","stargate-xds-dev-6bbd5448c"),
 ("test-multiple-services-node-local-plugin-01-77497c4797-8dmxn","1/1","Running","0","2d15h","10.5.134.224","ip-10-5-130-134","ReplicaSet","test-multiple-services-node-local-plugin-01-77497c4797"),
 ("test-multiple-services-node-local-plugin-01-77497c4797-d6mlc","1/1","Running","0","2d17h","10.5.222.205","ip-10-5-216-241","ReplicaSet","test-multiple-services-node-local-plugin-01-77497c4797"),
 ("test-multiple-services-node-local-plugin-02-5cb68b8df6-8gphk","1/1","Running","0","2d16h","10.5.133.213","ip-10-5-130-134","ReplicaSet","test-multiple-services-node-local-plugin-02-5cb68b8df6"),
 ("test-multiple-services-node-local-plugin-02-5cb68b8df6-d5qfw","1/1","Running","0","2d15h","10.5.142.78","ip-10-5-216-241","ReplicaSet","test-multiple-services-node-local-plugin-02-5cb68b8df6"),
]
POD_COLS = ["Name","Ready","Status","Restarts","Age","IP","Node","Nominated Node","Readiness Gates"]
def pods_current():
    rows = []
    for n,r,s,rs,a,ip,node,ok,on in pods:
        rows.append({"Cells":[n,r,s,rs,a,ip,node+SFX,"<none>","<none>"],"Namespace":NS,"Name":n,"UID":U(),
                     "Owners":[{"Kind":ok,"Name":on,"UID":U()}]})
    return {**ENV,"data":{"Columns":[{"Name":c,"Type":"string"} for c in POD_COLS],"Rows":rows,"Continue":"","RemainingItem":None}}
def table(headers, rows, sep=None):
    if sep: return "\n".join([sep.join(headers)]+[sep.join(map(str,r)) for r in rows])
    w=[max(len(str(x)) for x in col) for col in zip(headers,*rows)]
    return "\n".join("  ".join(str(c).ljust(w[i]) for i,c in enumerate(r)).rstrip() for r in [headers]+rows)
HDR = "ctx=q-b1-prv-eks-test ns=platform-infrastructure"
def pods_text_current():  # what format=text gives today (all columns, aligned, 2-space gaps)
    rows=[[n,r,s,rs,a,ip,node+SFX,"<none>","<none>"] for n,r,s,rs,a,ip,node,ok,on in pods]
    return f"context: q-b1-prv-eks-test  cluster: q-b1-prv-eks-test-proxy  namespace: {NS}\n"+table(POD_COLS,rows)
def pods_proposed():  # summary: drop none-columns, strip node domain suffix, tab separated
    rows=[[n,r,s,rs,a,ip,node] for n,r,s,rs,a,ip,node,ok,on in pods]
    return HDR+"\n"+table(["NAME","READY","STATUS","RESTARTS","AGE","IP","NODE"],rows,sep="\t")

# ---------------- events (warnings) ----------------
ev=[]
def E(t,obj,c,msg): ev.append({"time":t,"type":"Warning","reason":"Unhealthy" if "probe" in msg else "RequestFailed","object":obj,"count":c,"message":msg})
R="Readiness probe failed: HTTP probe failed with statuscode: 503"
for t,o in [("16:27:10","ping-29948658-jt4dg"),("16:34:00","pong-29948657-58qjz"),("16:34:49","ping-29948658-z9p7v"),("16:39:54","pong-29948679-rmqwg"),
 ("16:42:08","ping-29948680-vmsbl"),("16:45:35","pong-29948679-t7vhs"),("16:49:00","ping-29948680-tjmr7"),("16:51:41","pong-29948679-z9qst"),
 ("16:55:34","ping-29948680-r4bsd"),("16:58:49","pong-29948697-7r9bd"),("17:01:15","ping-29948700-r72vx"),("17:05:13","pong-29948697-879wg"),
 ("17:08:06","ping-29948700-tppgq"),("17:12:44","pong-29948697-znsqn"),("17:14:00","ping-29948700-wzxgx"),("17:18:58","pong-29948717-zw4qq"),
 ("17:20:09","ping-29948718-bxtdn"),("17:25:42","pong-29948717-b69mm"),("17:26:32","ping-29948718-9rlht")]:
    E("2026-12-10T%sZ"%t,"Pod/adastra-canary-"+o,2,R)
E("2026-12-10T16:51:23Z","Pod/adastra-canary-pong-29948679-t7vhs",1,'Liveness probe failed: Get "http://10.5.213.19:8080/health": dial tcp 10.5.213.19:8080: connect: connection refused')
E("2026-12-10T16:58:31Z","Pod/adastra-canary-pong-29948679-z9qst",1,'Readiness probe failed: Get "http://10.5.218.123:8080/health": dial tcp 10.5.218.123:8080: connect: connection refused')
E("2026-12-10T17:23:44Z","Certificate/logging-aggregation-layer",7779,'Failed to create CertificateRequest: certificaterequests.cert-manager.io "logging-aggregation-layer-2" already exists')
ev.sort(key=lambda e:e["time"])
def events_current(): return {**ENV,"data":ev}
def events_text_current():
    rows=[[e["time"],e["type"],e["reason"],e["object"],e["count"],e["message"]] for e in ev]
    return f"context: q-b1-prv-eks-test  cluster: q-b1-prv-eks-test-proxy  namespace: {NS}\n"+table(["LAST SEEN","TYPE","REASON","OBJECT","COUNT","MESSAGE"],rows)
def events_proposed():  # newest first, short time, strip repeated 'Pod/adastra-canary-' prefix not done (kept honest), group identical messages
    from collections import OrderedDict
    g=OrderedDict()
    for e in ev:
        k=(e["reason"],e["message"] if e["count"]>2 or "Certificate" in e["object"] else e["message"].split(":")[0]+(":"+e["message"].split(":")[1] if "statuscode" in e["message"] else ""))
        g.setdefault((e["reason"],e["message"]),[]).append(e)
    lines=[HDR+"  (warnings, grouped by reason+message)"]
    lines.append("COUNT\tOBJECTS\tLAST\tREASON\tMESSAGE")
    for (reason,msg),es in sorted(g.items(),key=lambda kv:-sum(e["count"] for e in kv[1])):
        objs=", ".join(e["object"] for e in es[:2])+(f" +{len(es)-2} more" if len(es)>2 else "")
        lines.append(f'{sum(e["count"] for e in es)}\t{objs}\t{es[-1]["time"][11:19]}\t{reason}\t{msg}')
    return "\n".join(lines)

# ---------------- pod describe (cert-scanner) ----------------
def pod_describe():
    ann={"fluentbit.io/exclude":"true","prometheus.qualtrics.com/billing_team":"platform-infrastructure","prometheus.qualtrics.com/k8s":"true",
     "prometheus.qualtrics.com/port":"http","prometheus.qualtrics.com/role":"cert-scanner","scaleops.sh/admission":"true","scaleops.sh/applied-policy":"production",
     "scaleops.sh/ephemeral-storage-applied":"true",
     "scaleops.sh/last-applied-resources":'{"cert-scanner":{"requests":{"cpu":"11m","ephemeral-storage":"33101249","memory":"22549999"}}}',
     "scaleops.sh/managed-containers":'{"containers":[{"name":"cert-scanner"}],"initContainers":null}',
     "scaleops.sh/managed-keep-limit-cpu":"true","scaleops.sh/managed-keep-limit-memory":"true",
     "scaleops.sh/origin-resources":'{"cert-scanner":{"requests":{"cpu":"100m","memory":"100Mi"}}}'}
    labels={"app.kubernetes.io/instance":"cert-scanner","app.kubernetes.io/name":"cert-scanner","billing_team":"platform-infrastructure","pod-template-hash":"76759fdd48",
     "qualtrics.com/billing-team":"platform-infrastructure","qualtrics.com/workload-type":"service","scaleops.sh/applied-recommendation":"deployment-cert-scanner-ee7cdc51be83",
     "scaleops.sh/managed":"true","topology.kubernetes.io/region":"us-west-2","topology.kubernetes.io/zone":"us-west-2a","vector.dev/exclude":"true"}
    probe={"failureThreshold":3,"httpGet":{"path":"/health","port":"http","scheme":"HTTP"},"periodSeconds":10,"successThreshold":1,"timeoutSeconds":1}
    res={"cpu":"11m","ephemeral-storage":"33101249","memory":"22549999"}
    vm=[{"mountPath":"/etc/cert-scanner/config","name":"cert-scanner-config","readOnly":True},{"mountPath":"/etc/cert-scanner/hosts","name":"cert-scanner-hosts","readOnly":True},
        {"mountPath":"/opt/ca/qualtrics-roots.pem","name":"trust-bundle","subPath":"qualtrics-roots.pem"},
        {"mountPath":"/var/run/secrets/kubernetes.io/serviceaccount","name":"kube-api-access-jncgb","readOnly":True}]
    ts=lambda t:{"lastProbeTime":None,"lastTransitionTime":t,"observedGeneration":1,"status":"True"}
    conds=[{**ts("2026-12-08T00:32:05Z"),"type":"PodReadyToStartContainers"},{**ts("2026-12-08T00:31:35Z"),"type":"Initialized"},{**ts("2026-12-08T18:04:17Z"),"type":"Ready"},
           {**ts("2026-12-08T18:04:17Z"),"type":"ContainersReady"},{**ts("2026-12-08T00:31:35Z"),"type":"PodScheduled"}]
    obj={"apiVersion":"v1","kind":"Pod","metadata":{"annotations":ann,"creationTimestamp":"2026-12-08T00:31:35Z","generateName":"cert-scanner-76759fdd48-","generation":1,"labels":labels,
      "name":"cert-scanner-76759fdd48-nsh45","namespace":NS,"ownerReferences":[{"apiVersion":"apps/v1","blockOwnerDeletion":True,"controller":True,"kind":"ReplicaSet","name":"cert-scanner-76759fdd48","uid":U()}],
      "resourceVersion":"626344817","uid":U()},
     "spec":{"containers":[{"args":["scan","-c","/etc/cert-scanner/config/config.yaml"],"env":[{"name":"CERT_SCANNER_POD_NAME","valueFrom":{"fieldRef":{"apiVersion":"v1","fieldPath":"metadata.name"}}}],
        "image":"prod-registry.b1-prv.qops.net:5001/platform-infrastructure/cert-scanner:v0.0.2","imagePullPolicy":"Always","livenessProbe":probe,"name":"cert-scanner",
        "ports":[{"containerPort":9253,"name":"http","protocol":"TCP"}],"readinessProbe":probe,"resources":{"requests":res},
        "securityContext":{"capabilities":{"drop":["ALL"]},"readOnlyRootFilesystem":True,"runAsNonRoot":True,"runAsUser":1000},
        "terminationMessagePath":"/dev/termination-log","terminationMessagePolicy":"File","volumeMounts":vm}],
      "dnsPolicy":"ClusterFirst","enableServiceLinks":True,"nodeName":"ip-10-5-130-134"+SFX,
      "nodeSelector":{"kubernetes.io/arch":"amd64","qualtrics.com/pool":"default","qualtrics.com/workload-type":"service"},
      "preemptionPolicy":"PreemptLowerPriority","priority":0,"restartPolicy":"Always","schedulerName":"default-scheduler","securityContext":{},
      "serviceAccount":"default","serviceAccountName":"default","terminationGracePeriodSeconds":30,
      "tolerations":[{"effect":"NoExecute","key":"node.kubernetes.io/not-ready","operator":"Exists","tolerationSeconds":300},
                     {"effect":"NoExecute","key":"node.kubernetes.io/unreachable","operator":"Exists","tolerationSeconds":300}],
      "volumes":[{"configMap":{"defaultMode":420,"name":"cert-scanner"},"name":"cert-scanner-config"},{"configMap":{"defaultMode":420,"name":"cert-scanner-hosts"},"name":"cert-scanner-hosts"},
        {"configMap":{"defaultMode":420,"name":"qualtrics-ca"},"name":"trust-bundle"},
        {"name":"kube-api-access-jncgb","projected":{"defaultMode":420,"sources":[{"serviceAccountToken":{"expirationSeconds":3607,"path":"token"}},
          {"configMap":{"items":[{"key":"ca.crt","path":"ca.crt"}],"name":"kube-root-ca.crt"}},
          {"downwardAPI":{"items":[{"fieldRef":{"apiVersion":"v1","fieldPath":"metadata.namespace"},"path":"namespace"}]}}]}}]},
     "status":{"conditions":conds,"containerStatuses":[{"allocatedResources":res,"containerID":"containerd://0b791355e419d37d07c6ca48c21572301dacfd05f229003bef9c302a5a9c9ce8",
        "image":"prod-registry.b1-prv.qops.net:5001/platform-infrastructure/cert-scanner:v0.0.2",
        "imageID":"prod-registry.b1-prv.qops.net:5001/platform-infrastructure/cert-scanner@"+D(),
        "lastState":{"terminated":{"containerID":"containerd://2c51c82f38a0b94f4afd090e90474c6e58fded14dca2ecce70662d5d32f02510","exitCode":2,"finishedAt":"2026-12-08T18:04:14Z","reason":"Error","startedAt":"2026-12-08T01:35:20Z"}},
        "name":"cert-scanner","ready":True,"resources":{"requests":res},"restartCount":2,"started":True,"state":{"running":{"startedAt":"2026-12-08T18:04:17Z"}},
        "user":{"linux":{"gid":0,"supplementalGroups":[0],"uid":1000}},
        "volumeMounts":[{**m,"recursiveReadOnly":"Disabled"} if m.get("readOnly") else m for m in vm]}],
      "hostIP":"10.5.130.134","hostIPs":[{"ip":"10.5.130.134"}],"observedGeneration":1,"phase":"Running","podIP":"10.5.198.24","podIPs":[{"ip":"10.5.198.24"}],
      "qosClass":"Burstable","startTime":"2026-12-08T00:31:35Z"}}
    return {**ENV,"data":{"object":obj,"events":[]}}

# ---------------- node describe ----------------
def node_describe():
    imgs=[("orch/k8s/imported/scaleops-sh","v1.36.3",562133788),("orch/k8s/cilium-spi0-fix","b15cb769431505edab47ef3d283ec6e134cf4d8c",266350539),
     ("orch/k8s/kubectl-aws","0753ce72b351c0793c1cb7bda712c75cb6a3b7ba",224944973),("secdev/crowdstrike/falcon-sensor","8.13.0-19705",129441712),
     ("orch/k8s/imported/aws-efs-csi-driver","3.6.0-r2",120796294),("engvis/vector","0.62.0-20261201T102126Z.776794f3",53072831),
     ("orch/k8s/imported/aws-ebs-csi-driver","1.67.2-r0",51767871),("orch/k8s/imported/aws-ebs-csi-driver","1.67.2-r2",51087507),
     ("orch/k8s/imported/cilium-envoy","1.17.18-r23",46274263),("orch/k8s/imported/cilium-operator-aws","1.17.18-r23",44232196),
     ("orch/k8s/imported/envoyproxy-gateway","v1.8.6-r4",43328377),("orch/k8s/imported/secrets-store-csi-driver","v1.6.2-r1",30382006),
     ("platform-infrastructure/service-discovery/qcoredns","v0.0.25",27114166),("orch/k8s/nodescape","b015120c6bf63fd88342a3be0fb3ed946ca14e39",25592429),
     ("engvis/k8s/imported/kubectl-bash","1.35.11",24438833),("orch/k8s/nebula-host","8440696c889ad191c10bafe17f5e3c2ace6f521d",23593253),
     ("engvis/k8s/imported/goose","3.30.2",22240211),("orch/k8s/imported/kubectl","latest",19076778),
     ("platform-infrastructure/adastra-nebula-sidecar","v0.0.117",16210382),("orch/k8s/imported/vault-csi-provider","v1.7.4-r14",15912166),
     ("platform-infrastructure/cgroup-memory-reclaim","v0.0.24",14037046),("orch/k8s/cilium-rotate-ipsec","191946307f0533135440e455996b8b13d038d41d",12690459),
     ("engvis/prometheus/rules","latest",9534976),("platform-infrastructure/adastra-canary-app","v0.0.117",9394214),
     ("orch/k8s/imported/csi-livenessprobe","v2.20.0-r6",8505167),("orch/k8s/imported/csi-livenessprobe","v2.20.0-r4",8484923),
     ("orch/k8s/imported/csi-node-driver-registrar","v2.18.0-r7",8444151),("orch/k8s/imported/csi-node-driver-registrar","v2.18.0-r4",8408342),
     ("dtool/deployment-verification-results-collector","latest",8193554),("platform-infrastructure/ping-monitor","0.0.6",7702329),
     ("engvis/k8s/imported/prometheus-node-exporter","1.13.1-r0",7465747),("service-discovery/dns-canary","b14a1fd1a58e16b3ca506bb62883bcbf96c54bb9",5970993)]
    images=[{"names":["prod-registry.b1-prv.qops.net:5001/%s@%s"%(p,D()),"prod-registry.b1-prv.qops.net:5001/%s:%s"%(p,t)],"sizeBytes":s} for p,t,s in imgs]
    images+=[{"names":["registry-app.b1-prv.qops.net:5001/engvis/prometheus/rules@"+D()],"sizeBytes":9534000+i} for i in range(7)]
    labels={"beta.kubernetes.io/arch":"amd64","beta.kubernetes.io/instance-type":"c6a.xlarge","beta.kubernetes.io/os":"linux","failure-domain.beta.kubernetes.io/region":"us-west-2",
     "failure-domain.beta.kubernetes.io/zone":"us-west-2b","k8s.io/cloud-provider-aws":"7fb6acd93ffd73dd2c0d0ce9ad19c4a3","karpenter.k8s.aws/ec2nodeclass":"bottlerocket-standard",
     "karpenter.k8s.aws/instance-capability-flex":"false","karpenter.k8s.aws/instance-category":"c","karpenter.k8s.aws/instance-cpu":"4","karpenter.k8s.aws/instance-cpu-manufacturer":"amd",
     "karpenter.k8s.aws/instance-cpu-sustained-clock-speed-mhz":"3600","karpenter.k8s.aws/instance-ebs-bandwidth":"10000","karpenter.k8s.aws/instance-encryption-in-transit-supported":"true",
     "karpenter.k8s.aws/instance-family":"c6a","karpenter.k8s.aws/instance-generation":"6","karpenter.k8s.aws/instance-hypervisor":"nitro","karpenter.k8s.aws/instance-memory":"8192",
     "karpenter.k8s.aws/instance-network-bandwidth":"1562","karpenter.k8s.aws/instance-size":"xlarge","karpenter.k8s.aws/instance-tenancy":"default","karpenter.sh/capacity-type":"on-demand",
     "karpenter.sh/do-not-sync-taints":"true","karpenter.sh/initialized":"true","karpenter.sh/nodepool":"on-demand-default-batch","karpenter.sh/registered":"true","kubernetes.io/arch":"amd64",
     "kubernetes.io/hostname":"ip-10-5-217-182"+SFX,"kubernetes.io/os":"linux","node.kubernetes.io/instance-type":"c6a.xlarge","qualtrics.com/base-os":"bottlerocket",
     "qualtrics.com/node-provisioner":"karpenter","qualtrics.com/pool":"default","qualtrics.com/rotation-epoch":"20261117T192827Z","qualtrics.com/workload-type":"batch",
     "topology.ebs.csi.aws.com/zone":"us-west-2b","topology.k8s.aws/zone-id":"usw2-az1","topology.kubernetes.io/region":"us-west-2","topology.kubernetes.io/zone":"us-west-2b"}
    ann={"alpha.kubernetes.io/provided-node-ip":"10.5.217.182","csi.volume.kubernetes.io/nodeid":'{"ebs.csi.aws.com":"i-0e2ddf749f022c456","efs.csi.aws.com":"i-0e2ddf749f022c456","secrets-store.csi.k8s.io":"ip-10-5-217-182'+SFX+'"}',
     "karpenter.k8s.aws/ec2nodeclass-hash":"8791351076885096591","karpenter.k8s.aws/ec2nodeclass-hash-version":"v5","karpenter.k8s.aws/instance-profile-name":"q-b1-prv-eks-test_2616590308675872799",
     "karpenter.sh/nodeclaim-min-values-relaxed":"false","karpenter.sh/nodepool-hash":"13283784509822866644","karpenter.sh/nodepool-hash-version":"v3","node.alpha.kubernetes.io/ttl":"0",
     "volumes.kubernetes.io/controller-managed-attach-detach":"true"}
    cond=lambda t,r,m,s,tr:{"lastHeartbeatTime":"2026-12-10T17:27:04Z","lastTransitionTime":tr,"message":m,"reason":r,"status":s,"type":t}
    node={"apiVersion":"v1","kind":"Node","metadata":{"annotations":ann,"creationTimestamp":"2026-12-08T02:03:13Z","finalizers":["karpenter.sh/termination"],"labels":labels,
      "name":"ip-10-5-217-182"+SFX,"ownerReferences":[{"apiVersion":"karpenter.sh/v1","blockOwnerDeletion":True,"kind":"NodeClaim","name":"on-demand-default-batch-d7qzp","uid":U()}],
      "resourceVersion":"632219934","uid":U()},"spec":{"providerID":"aws:///us-west-2b/i-0e2ddf749f022c456"},
      "status":{"addresses":[{"address":"10.5.217.182","type":"InternalIP"},{"address":"ip-10-5-217-182"+SFX,"type":"InternalDNS"},{"address":"ip-10-5-217-182"+SFX,"type":"Hostname"}],
       "allocatable":{"cpu":"3920m","ephemeral-storage":"90668898562","hugepages-1Gi":"0","hugepages-2Mi":"0","memory":"6900468Ki","pods":"58"},
       "capacity":{"cpu":"4","ephemeral-storage":"97214Mi","hugepages-1Gi":"0","hugepages-2Mi":"0","memory":"7917300Ki","pods":"58"},
       "conditions":[cond("NetworkUnavailable","CiliumIsUp","Cilium is running on this node","False","2026-12-08T02:04:04Z"),
        cond("MemoryPressure","KubeletHasSufficientMemory","kubelet has sufficient memory available","False","2026-12-08T02:03:12Z"),
        cond("DiskPressure","KubeletHasNoDiskPressure","kubelet has no disk pressure","False","2026-12-08T02:03:12Z"),
        cond("PIDPressure","KubeletHasSufficientPID","kubelet has sufficient PID available","False","2026-12-08T02:03:12Z"),
        cond("Ready","KubeletReady","kubelet is posting ready status","True","2026-12-08T02:03:12Z")],
       "daemonEndpoints":{"kubeletEndpoint":{"Port":10250}},"features":{"supplementalGroupsPolicy":True},"images":images,
       "nodeInfo":{"architecture":"amd64","bootID":U(),"containerRuntimeVersion":"containerd://2.3.7+bottlerocket","kernelVersion":"6.12.115","kubeProxyVersion":"",
        "kubeletVersion":"v1.35.9-eks-577a51e","machineID":"ec225015d6d8040cf2fd8d07f1d2d838","operatingSystem":"linux","osImage":"Bottlerocket OS 1.70.0 (aws-k8s-1.35)",
        "swap":{"capacity":1073737728},"systemUUID":"ec225015-d6d8-040c-f2fd-8d07f1d2d838"},
       "runtimeHandlers":[{"features":{"recursiveReadOnlyMounts":True,"userNamespaces":True},"name":""},{"features":{"recursiveReadOnlyMounts":True,"userNamespaces":True},"name":"runc"}]}}
    nev=[("2026-12-10T16:32:06Z","DisruptionBlocked",2,'Pod has "karpenter.sh/do-not-disrupt" annotation (Pod=engvis/k8s-monitor-s3-partition-updater-29948670-5tp7b)'),
         ("2026-12-10T16:40:48Z","DisruptionBlocked",1,'Pod has "karpenter.sh/do-not-disrupt" annotation (Pod=engvis/k8s-monitor-s3-partition-updater-29948680-f2rr7)'),
         ("2026-12-10T16:52:34Z","DisruptionBlocked",2,'Pod has "karpenter.sh/do-not-disrupt" annotation (Pod=engvis/k8s-monitor-s3-partition-updater-29948690-x87q2)'),
         ("2026-12-10T17:02:25Z","DisruptionBlocked",2,'Pod has "karpenter.sh/do-not-disrupt" annotation (Pod=engvis/k8s-monitor-s3-partition-updater-29948700-jsxzn)'),
         ("2026-12-10T17:18:37Z","Unconsolidatable",60,'NodePool "on-demand-default-batch" has consolidation policy WhenEmpty, but node is not empty'),
         ("2026-12-10T17:20:02Z","DisruptionBlocked",29,'(combined from similar events): Pod has "karpenter.sh/do-not-disrupt" annotation (Pod=engvis/k8s-monitor-s3-partition-updater-29948720-w7z4p)')]
    events=[{"time":t,"type":"Normal","reason":r,"object":"Node/ip-10-5-217-182"+SFX,"count":c,"message":m} for t,r,c,m in nev]
    return {**ENV,"data":{"object":node,"events":events}}
