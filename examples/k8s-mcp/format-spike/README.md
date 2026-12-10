# k8s-mcp output format spike

Throwaway measurement scripts (Python 3, stdlib only) comparing ways of returning
Kubernetes data to an AI agent: current pretty JSON, minified JSON, YAML, cleaned YAML,
aligned/TSV tables and curated describe text. Results and the resulting design are in
`docs/k8s-mcp-usability-review.md` section 3.7.

- `samples.py`: sample payloads rebuilt from real k8s-mcp responses (platform-infrastructure,
  2026-12-10). UIDs and image digests are synthetic. Contains internal cluster/registry names
  from that session; review before publishing outside the team.
- `api_resources_sample.json`: the real `k8s_api_resources` response (namespaced kinds).
- `run.py`: renders every variant and prints bytes and a crude token proxy
  (words/4, digit groups/3, punctuation 1 each, whitespace run 1). Not a real tokenizer.

Run: `python3 -I run.py` (set `SPIKE_OUT=<dir>` to choose where the rendered samples are written;
default `$TMPDIR/k8s-format-spike-out`).

Not part of any Go module; nothing here is built or tested by CI.
