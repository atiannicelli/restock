#!/usr/bin/env python3
"""Add a release to Snug Harbor's Sparkle appcast.

Signs the DMG with Sparkle's sign_update (EdDSA), then writes an <item> for it at the top of the appcast, replacing any
item with the same build number and keeping the newest --keep items. The appcast is served from GitHub Pages at
https://atiannicelli.github.io/snug-harbor/appcast.xml and the DMG from the GitHub release.

    packaging/sparkle/appcast.py --appcast pages/appcast.xml --archive build/SnugHarbor-1.2.0.dmg \\
        --version 1.2.0 --build 345 --ed-key-file sparkle_private_key \\
        --url https://github.com/atiannicelli/snug-harbor/releases/download/v1.2.0/SnugHarbor-1.2.0.dmg
"""

from __future__ import annotations

import argparse
import email.utils
import re
import subprocess
import sys
import xml.etree.ElementTree as ET
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SPARKLE = "http://www.andymatuschak.org/xml-namespaces/sparkle"
DC = "http://purl.org/dc/elements/1.1/"
FEED_URL = "https://atiannicelli.github.io/snug-harbor/appcast.xml"
REPO_URL = "https://github.com/atiannicelli/snug-harbor"
DEFAULT_SIGN_UPDATE = ROOT / "app/.build/artifacts/sparkle/Sparkle/bin/sign_update"

ET.register_namespace("sparkle", SPARKLE)
ET.register_namespace("dc", DC)


def sp(tag: str) -> str:
    return f"{{{SPARKLE}}}{tag}"


def sign(sign_update: Path, key_file: Path, archive: Path) -> tuple[str, str]:
    out = subprocess.run(
        [str(sign_update), "--ed-key-file", str(key_file), str(archive)], check=True, capture_output=True, text=True
    ).stdout
    signature = re.search(r'sparkle:edSignature="([^"]+)"', out)
    length = re.search(r'length="(\d+)"', out)
    if not signature or not length:
        sys.exit(f"appcast: unexpected sign_update output: {out!r}")
    return signature.group(1), length.group(1)


def load(path: Path) -> tuple[ET.ElementTree, ET.Element]:
    if path.exists():
        tree = ET.parse(path)
        channel = tree.getroot().find("channel")
        if channel is None:
            sys.exit(f"appcast: {path} has no <channel>")
        return tree, channel
    rss = ET.Element("rss", {"version": "2.0"})
    channel = ET.SubElement(rss, "channel")
    ET.SubElement(channel, "title").text = "Snug Harbor"
    ET.SubElement(channel, "link").text = FEED_URL
    ET.SubElement(channel, "description").text = "Updates for Snug Harbor"
    ET.SubElement(channel, "language").text = "en"
    return ET.ElementTree(rss), channel


def item(args: argparse.Namespace, signature: str, length: str) -> ET.Element:
    el = ET.Element("item")
    ET.SubElement(el, "title").text = f"Snug Harbor {args.version}"
    ET.SubElement(el, "pubDate").text = email.utils.formatdate(usegmt=True)
    ET.SubElement(el, sp("version")).text = args.build
    ET.SubElement(el, sp("shortVersionString")).text = args.version
    ET.SubElement(el, sp("minimumSystemVersion")).text = args.minimum_system_version
    ET.SubElement(el, sp("hardwareRequirements")).text = "arm64"
    ET.SubElement(el, sp("fullReleaseNotesLink")).text = (
        args.release_notes_url or f"{REPO_URL}/releases/tag/v{args.version}"
    )
    ET.SubElement(
        el,
        "enclosure",
        {"url": args.url, "length": length, "type": "application/octet-stream", sp("edSignature"): signature},
    )
    return el


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--appcast", type=Path, required=True, help="appcast.xml to update (created if missing)")
    parser.add_argument("--archive", type=Path, required=True, help="the release DMG")
    parser.add_argument("--version", required=True, help="CFBundleShortVersionString")
    parser.add_argument("--build", required=True, help="CFBundleVersion, which Sparkle compares")
    parser.add_argument("--url", required=True, help="download URL of the DMG")
    parser.add_argument("--ed-key-file", type=Path, required=True, help="Sparkle EdDSA private key (generate_keys -x)")
    parser.add_argument("--release-notes-url", help="default: the GitHub release page")
    parser.add_argument("--minimum-system-version", default="26.0")
    parser.add_argument("--sign-update", type=Path, default=DEFAULT_SIGN_UPDATE)
    parser.add_argument("--keep", type=int, default=10, help="number of releases to keep in the feed")
    args = parser.parse_args()

    signature, length = sign(args.sign_update, args.ed_key_file, args.archive)
    tree, channel = load(args.appcast)
    for old in channel.findall("item"):
        if old.findtext(sp("version")) == args.build:
            channel.remove(old)
    items = channel.findall("item")
    position = list(channel).index(items[0]) if items else len(channel)
    channel.insert(position, item(args, signature, length))
    for old in channel.findall("item")[args.keep :]:
        channel.remove(old)

    ET.indent(tree, space="  ")
    args.appcast.parent.mkdir(parents=True, exist_ok=True)
    tree.write(args.appcast, encoding="utf-8", xml_declaration=True)
    print(f"appcast: {args.appcast} now offers {args.version} ({args.build})")


if __name__ == "__main__":
    main()
