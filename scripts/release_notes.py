#!/usr/bin/env python3
"""Build concise GitHub Release notes from an exact CHANGELOG version section."""

import argparse
import os
from pathlib import Path
import re
from urllib.parse import quote


VERSION = re.compile(r"^v?\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?$")
REPOSITORY = re.compile(r"^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$")


def version_sections(text):
    headings = list(re.finditer(r"^##[ \t]+(.+?)[ \t]*$", text, re.MULTILINE))
    sections = []
    for index, match in enumerate(headings):
        heading = match.group(1).strip()
        token = heading.split()[0].strip("[]")
        if not VERSION.fullmatch(token):
            continue
        end = headings[index + 1].start() if index + 1 < len(headings) else len(text)
        sections.append((token, text[match.end():end].strip()))
    return sections


def build_notes(changelog, tag, repo, custom=""):
    if not VERSION.fullmatch(tag):
        raise ValueError("Release tag must be a version such as v3.2.3")
    if not REPOSITORY.fullmatch(repo):
        raise ValueError("Repository must have the form owner/repository")

    sections = version_sections(changelog)
    index = next((i for i, (version, _) in enumerate(sections)
                  if version.lstrip("v") == tag.lstrip("v")), None)
    if custom.strip():
        body = custom.strip()
    elif index is not None and sections[index][1]:
        body = sections[index][1]
    else:
        raise ValueError(f"No exact CHANGELOG section for {tag}; add one or provide custom notes")

    summary = ""
    if body.startswith(">"):
        lines = body.splitlines()
        count = 0
        while count < len(lines) and lines[count].startswith(">"):
            count += 1
        summary = "\n".join(lines[:count])
        body = "\n".join(lines[count:]).strip()

    base = f"https://github.com/{repo}"
    encoded_tag = quote(tag, safe="")
    image_tag = tag[1:] if tag.startswith("v") else tag
    downloads = f"{base}/releases/download/{encoded_tag}"
    guide = f"{base}/blob/{encoded_tag}/README.md"
    parts = []
    if summary:
        parts.append(summary)
    parts.append(
        "## 📦 下载\n\n"
        "| 使用环境 | 下载文件 |\n"
        "| :--- | :--- |\n"
        f"| Windows 桌面 / 云电脑 | [Windows x64 ZIP]({downloads}/cloudgrow-win-amd64.zip) |\n"
        f"| Linux x64 裸机 | [Linux x64 TAR.GZ]({downloads}/cloudgrow-linux-amd64.tar.gz) |\n"
        f"| Docker / NAS | `ghcr.io/{repo}:{image_tag}` · amd64 / arm64 |\n"
        f"| 完整性校验 | [SHA256SUMS.txt]({downloads}/SHA256SUMS.txt) |"
    )
    if body:
        parts.append("## 本次更新\n\n" + body)
    parts.append(
        "## ⬆️ 升级指引\n\n"
        "升级前建议备份数据目录；保留原有挂载或数据目录，不要用空目录覆盖。\n\n"
        "### Windows 桌面 / 云电脑\n\n"
        "1. 退出托盘中的 CloudGrow。\n"
        "2. 解压新版，用程序及随包驱动更新原运行目录。\n"
        "3. 保留原有 `accounts/`、`state/`、`logs/` 等数据，重新启动。\n\n"
        "### Docker / NAS\n\n"
        "拉取本版本镜像，再按原部署配置重建容器，保持 `/data` 挂载不变：\n\n"
        f"```bash\ndocker pull ghcr.io/{repo}:{image_tag}\n```\n\n"
        "仅拉取镜像不会更新正在运行的容器；请通过 Compose 或 NAS 容器管理器完成重建。\n\n"
        "### Linux 裸机\n\n"
        "停止旧进程，更新程序及随包驱动，保留数据目录后重新启动。"
        f"浏览器与系统依赖要求见 [部署文档]({guide})。"
    )
    links = [f"[使用文档]({guide})", f"[反馈问题]({base}/issues)"]
    if index is not None and index + 1 < len(sections):
        previous = sections[index + 1][0]
        links.insert(0, f"[完整变更]({base}/compare/{quote(previous, safe='')}...{encoded_tag})")
    parts.append(" · ".join(links))
    return "\n\n---\n\n".join(parts) + "\n"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--tag", required=True)
    parser.add_argument("--repo", required=True)
    parser.add_argument("--changelog", default="CHANGELOG.md")
    parser.add_argument("--output", default="release-notes.md")
    args = parser.parse_args()
    custom = os.environ.get("CUSTOM_NOTES", "")
    changelog = Path(args.changelog).read_text(encoding="utf-8")
    try:
        notes = build_notes(changelog, args.tag.strip(), args.repo.strip(), custom)
    except ValueError as exc:
        parser.error(str(exc))
    Path(args.output).write_text(notes, encoding="utf-8")


if __name__ == "__main__":
    main()
