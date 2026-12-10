#!/usr/bin/env python3
"""Generate docs/api-reference.md from the CRD schemas in config/crd/bases (make api-reference). No dependencies beyond PyYAML."""
import glob, sys, yaml
out = ["# API reference", "", "Generated from `config/crd/bases` by `hack/gen-api-reference.py`; do not edit by hand. Regenerate with `make api-reference`.", ""]
def walk(schema, path, rows, req):
    for name, s in sorted((schema.get("properties") or {}).items()):
        p = f"{path}.{name}" if path else name
        t = s.get("type", "object")
        if t == "array": t = f"[]{(s.get('items') or {}).get('type', 'object')}"
        extra = []
        if "enum" in s: extra.append("one of: " + ", ".join(f"`{e}`" for e in s["enum"]))
        if "default" in s: extra.append(f"default `{s['default']}`")
        for k, label in (("minimum", "min"), ("maximum", "max"), ("pattern", "pattern"), ("minLength", "minLength"), ("maxLength", "maxLength"), ("format", "format")):
            if k in s: extra.append(f"{label} `{s[k]}`")
        d = " ".join((s.get("description") or "").split())
        rows.append((p, t, "yes" if name in req else "", (d + (" (" + "; ".join(extra) + ")" if extra else "")).strip()))
        if s.get("type") == "object" or "properties" in s: walk(s, p, rows, set(s.get("required") or []))
        if s.get("type") == "array" and (s.get("items") or {}).get("properties"): walk(s["items"], p + "[]", rows, set(s["items"].get("required") or []))
for f in sorted(glob.glob("config/crd/bases/*.yaml")):
    crd = yaml.safe_load(open(f)); n = crd["spec"]["names"]
    for v in crd["spec"]["versions"]:
        out += [f"## {n['kind']} (`{crd['spec']['group']}/{v['name']}`, {crd['spec']['scope']}-scoped)", "",
                f"Plural `{n['plural']}`, short names: {', '.join(n.get('shortNames', [])) or 'none'}. Served: {v.get('served')}, storage: {v.get('storage')}.", ""]
        if v.get("additionalPrinterColumns"):
            out += ["Printer columns: " + ", ".join(f"`{c['name']}` (`{c['jsonPath']}`)" for c in v["additionalPrinterColumns"]), ""]
        for part in ("spec", "status"):
            sch = v["schema"]["openAPIV3Schema"]["properties"].get(part)
            if not sch: continue
            rows = []; walk(sch, "", rows, set(sch.get("required") or []))
            out += [f"### {part}", "", "| Field | Type | Required | Description |", "|---|---|---|---|"]
            out += [f"| `{p}` | {t} | {r} | {d.replace('|', '\\|')} |" for p, t, r, d in rows] + [""]
open("docs/api-reference.md", "w").write("\n".join(out))
print("wrote docs/api-reference.md,", len(out), "lines")
