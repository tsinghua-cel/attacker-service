"""Fill the two supplied OOXML templates, retaining styles, formulas and cached results."""

import string
import xml.etree.ElementTree as ET
import zipfile
from collections import defaultdict

NS = "{http://schemas.openxmlformats.org/spreadsheetml/2006/main}"
ET.register_namespace("x", NS[1:-1])


def settlement_sheet(template, runs):
    """Append the breakdown without moving any of the template's formula references."""
    if not any("settlement" in run for run in runs):
        return {}
    book = ET.fromstring(template.read("xl/workbook.xml"))
    rels = ET.fromstring(template.read("xl/_rels/workbook.xml.rels"))
    types = ET.fromstring(template.read("[Content_Types].xml"))
    sheets = book.find(NS + "sheets")
    number = max(int(sheet.get("sheetId")) for sheet in sheets) + 1
    path = f"xl/worksheets/sheet{number}.xml"
    rel = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
    ET.SubElement(sheets, NS + "sheet", {"name": "收益明细", "sheetId": str(number), f"{{{rel}}}id": "rIdIncome"})
    ET.SubElement(rels, rels[0].tag, Id="rIdIncome", Type=rel + "/worksheet", Target="/" + path)
    ET.SubElement(
        types, types.find("{*}Override").tag, PartName="/" + path,
        ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml",
    )
    sheet = ET.Element(NS + "worksheet")
    columns = ET.SubElement(sheet, NS + "cols")
    ET.SubElement(columns, NS + "col", min="1", max="9", width="24", customWidth="1")
    data = ET.SubElement(sheet, NS + "sheetData")

    def append(values):
        row = ET.SubElement(data, NS + "row", r=str(len(data) + 1))
        for letter, value in zip(string.ascii_uppercase, values):
            if value is None:
                continue
            if isinstance(value, bool):
                value = int(value)
            # Excel only keeps 15 significant digits in numeric cells.
            kind = "n" if isinstance(value, int) and abs(value) < 10**15 else "str"
            cell = ET.SubElement(row, NS + "c", r=letter + row.get("r"), t=kind)
            ET.SubElement(cell, NS + "v").text = str(value)

    fields = ("phase", "epoch", "validator_index", "agent", "cl_settled_gwei", "el_mev_gwei", "settled_gwei")
    append(["run_id", *fields, "missing_receipt_slots"])
    for run in runs:
        for entry in run.get("settlement", []):
            missing = ",".join(map(str, entry["missing_receipt_slots"]))
            append([run["manifest"]["run_id"], *(entry[k] for k in fields), missing or None])
    return {
        "xl/workbook.xml": book,
        "xl/_rels/workbook.xml.rels": rels,
        "[Content_Types].xml": types,
        path: sheet,
    }


def fill(source, target, updates, runs=()):
    with zipfile.ZipFile(source) as template, zipfile.ZipFile(target, "w", zipfile.ZIP_DEFLATED) as out:
        extra = settlement_sheet(template, runs)
        for name in dict.fromkeys([*template.namelist(), *extra]):
            if name in extra:
                content = ET.tostring(extra[name], encoding="utf-8", xml_declaration=True)
            else:
                content = template.read(name)
            if name in updates:
                root = ET.fromstring(content)
                cells = {c.get("r"): c for c in root.iter(NS + "c")}
                for address, value in updates[name].items():
                    c = cells[address]
                    data = c.find(NS + "v")
                    if value is None and c.find(NS + "f") is None:
                        if data is not None:
                            c.remove(data)
                        continue
                    if data is None:
                        data = ET.SubElement(c, NS + "v")
                    c.set("t", "n" if isinstance(value, (float, int)) else "str")
                    data.text = "n.a." if value is None else str(value)
                content = ET.tostring(root, encoding="utf-8", xml_declaration=True)
            out.writestr(name, content)
    with zipfile.ZipFile(target) as check:
        for name in updates:
            root = ET.fromstring(check.read(name))
            written = {c.get("r"): c.findtext(NS + "v") for c in root.iter(NS + "c")}
            for address, value in updates[name].items():
                if value is not None and written.get(address) != str(value):
                    raise ValueError(f"workbook verification failed at {name} {address}")


def put(updates, sheet, row, column, values):
    for letter, value in zip(string.ascii_uppercase[column - 1 :], values):
        updates[f"xl/worksheets/sheet{sheet}.xml"][f"{letter}{row}"] = value


def brief(run, templates, out):
    updates = defaultdict(dict)
    for number, row in enumerate(run["brief"], 21):
        values = [",".join(map(str, row[k])) or "无" for k in ("seen", "proposer", "attester")]
        put(updates, 1, number, 3, [*values, row["average"]])
    fill(templates / "第一阶段实验方案（简版）.xlsx", out, updates, [run])


def full(report, templates, out):
    # Match scenario positions in the original 18-run schedule so that
    # embedded cross-sheet references continue to work after recalculation.
    order = ("C B2 B1 V2", "V2 B1 B2 C", "B1 C V2 B2", "H0 H2", "H2 H0", "H0 H2")
    positions = [(i % 3, name) for i, group in enumerate(order) for name in group.split()]
    pairs = list(dict.fromkeys(r["manifest"]["pair_id"] for r in report["runs"]))
    if len(pairs) > 3:
        raise ValueError("a Stage 1 workbook holds three pairs")
    assigned = {name: i for i, name in enumerate(("R1", "R2", "R3")) if name in pairs}
    for pair in pairs:
        if pair not in assigned:
            assigned[pair] = next(i for i in range(3) if i not in assigned.values())
    updates = defaultdict(dict)
    for run in report["runs"]:
        m = run["manifest"]
        name = m["run_id"]
        n = positions.index((assigned[m["pair_id"]], m["scenario"]))
        put(
            updates,
            2,
            9 + n,
            3,
            [
                name,
                "收益对照" if m["scenario"].startswith("H") else "主实验",
                m["scenario"],
                m["pair_id"],
                *m["background_ids"],
                m["status"],
                run["path"],
                run["coverage"]["label"],
            ],
        )
        for index, r in enumerate(run["results"]):
            row = 10 + n * 8 + index
            put(updates, 4, row, 2, [name])
            keys = (
                "valid",
                "nondefault",
                "late",
                "people",
                "adjusted",
                "seen",
                "invalid",
                "new",
                "nondefault_rate",
                "late_rate",
                "adjusted_rate",
            )
            put(updates, 4, row, 5, [None if m.get("missing_round_logs") else r[k] for k in keys])
        for index, r in enumerate(run["execution"]):
            values = [name, r["phase"]]
            for role in ("proposer", "attester"):
                values.extend(r[role][k] for k in ("duties", "changed", "rate"))
            values.extend(
                r[k] for k in ("valid", "matched", "match_rate", "due", "settled", "net", "average")
            )
            if m.get("missing_round_logs"):
                values[8:11] = [None] * 3
            put(updates, 6, 10 + n * 4 + index, 2, values)
    for index, c in enumerate(report["comparisons"]):
        pair = assigned[c["pair_id"]]
        if c["role"] == "execution":
            row = 57 + pair * 6 + index % 6
            values = c["match_rate"] + c["average"]
        else:
            row = 9 + pair * 12 + (6 if c["role"] == "attester" else 0) + index % 6
            values = c["nondefault_rate"] + c["late_rate"]
        put(updates, 5, row, 2, [c["pair_id"]])
        put(updates, 5, row, 5, values)
    fill(templates / "第一阶段实验方案.xlsx", out, updates, report["runs"])


def usage_line(data):
    usage = data.get("usage")
    if not usage:
        return []
    rate = usage["cache_hit_rate"]
    percent = "n.a." if rate is None else f"{rate:.2%}"
    return [
        f"模型用量（仅含上报用量的请求） · prompt_tokens {usage['prompt_tokens']} · "
        f"cached_tokens {usage['cached_tokens']} · completion_tokens {usage['completion_tokens']} · "
        f"cache_hit_rate {percent}",
        "",
    ]


def export(report, templates, out):
    full(report, templates, out / "stage1.xlsx")
    text = [
        "# 第一阶段实验",
        "",
        f"晚到判据为区块接收偏移大于 {report['late_block_ms']} ms，投票首次收录间隔大于 {report['late_vote_slots']} slot。",
        "简版收益按 14 人平均。完整表按人次平均，缺少结算或执行证据时相应指标留空。",
        "",
    ]
    if len(report["runs"]) > 1:
        text.extend(usage_line(report))
    for run in report["runs"]:
        name = run["manifest"]["run_id"]
        brief(run, templates, out / f"{name}-brief.xlsx")
        text.extend(
            [
                f"## {name} · {run['coverage']['label']}",
                "",
                *usage_line(run),
                "|阶段|见晚到|确认调整出块|确认调整投票|人均 Gwei|",
                "|---|---|---|---|---|",
            ]
        )
        for r in run["brief"]:
            text.append("| " + " | ".join(str(v) if v is not None else "待结算" for v in r.values()) + " |")
        text.extend(
            [
                "",
                "|阶段|有效输出|缺少决策|执行未核验|已结人次|人均每 epoch Gwei|",
                "|---|---|---|---|---|---|",
            ]
        )
        for r in run["execution"]:
            missing = sum(r[role]["unverified"] for role in ("attester", "proposer"))
            average = "n.a." if r["average"] is None else f"{r['average']:.2f}"
            text.append(
                f"|{r['phase']}|{r['valid']}|{r['missed_duty']}|{missing}|"
                f"{r['settled']}/{r['due']}|{average}|"
            )
        if "settlement" in run:
            text.extend([
                "",
                "下表仅汇总已结算的智能体收益。模拟 EL/MEV 取最终链区块各节点有效接收偏移的中位数，"
                "每节点取最近一次有效记录。若无有效记录，该提议者所在 epoch 的总额待定。逐人明细见工作簿「收益明细」。",
                "",
                "|阶段|cl_settled_gwei|el_mev_gwei|settled_gwei|",
                "|---|---:|---:|---:|",
            ])
            for r in run["execution"]:
                values = [r[k] for k in ("phase", "cl_settled_gwei", "el_mev_gwei", "settled_gwei")]
                text.append("|" + "|".join("待结算" if v is None else str(v) for v in values) + "|")
        text.append("")
    (out / "summary.md").write_text("\n".join(text))
