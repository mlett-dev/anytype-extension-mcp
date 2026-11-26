"""Files properties: linking existing file objects through the quality layer.

REST v1 reports every file layout (file, image, audio, video, pdf) as
"basic". Version 0.50.0 checked that layout and refused every real file with
"links to a non-file object", on all four write paths and in quality-plan.
This suite links real uploads of each kind and reads the stored list back
after every step, because a refusal or a lost link is only visible there.
"""

import pathlib
import struct
import subprocess
import uuid
import wave
import zlib

from harness import IN_ROOT as _IN_ROOT

IN_ROOT = pathlib.Path(_IN_ROOT)


def _png():
    def chunk(kind, data):
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data))
    raw = b"\x00\xff\x00\x00"  # one red pixel, filter byte first
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", 1, 1, 8, 2, 0, 0, 0))
            + chunk(b"IDAT", zlib.compress(raw)) + chunk(b"IEND", b""))


def _pdf():
    return (b"%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n"
            b"2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj\n"
            b"3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 72 72]>>endobj\n"
            b"trailer<</Root 1 0 R>>\n%%EOF\n")


def _stage(directory):
    directory.mkdir(parents=True)
    (directory / "probe.pdf").write_bytes(_pdf())
    (directory / "probe.png").write_bytes(_png())
    with wave.open(str(directory / "probe.wav"), "wb") as w:
        w.setnchannels(1)
        w.setsampwidth(2)
        w.setframerate(8000)
        w.writeframes(b"\x00\x00" * 800)
    files = {"pdf": ("probe.pdf", "file"), "image": ("probe.png", "image"), "audio": ("probe.wav", "audio")}
    try:
        subprocess.run(["ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "color=c=blue:s=16x16:d=1",
                        "-pix_fmt", "yuv420p", str(directory / "probe.mp4")], check=True, timeout=60)
        files["video"] = ("probe.mp4", "video")
    except (OSError, subprocess.SubprocessError):
        pass  # no ffmpeg: the other kinds still cover the check
    return files


def run(s):
    staging = IN_ROOT / f"livetest-fileprop-{uuid.uuid4().hex[:8]}"
    try:
        files = _stage(staging)
        ids = {}
        for kind, (name, hint) in files.items():
            up = s.c.call("file-upload", space_id=s.space_id,
                          staged_path=f"{staging.name}/{name}", type=hint)
            ids[kind] = up["object_id"]
            s.track(ids[kind])
        s.check("every kind uploaded", len(ids) == len(files), ids)

        prop = s.c.call("create-property", space_id=s.space_id, name=s.probe("dateien"), format="files")
        prop = prop.get("property") or prop
        s.track(prop["id"])
        key = prop["key"]
        target = s.page("dateiziel")
        other = s.page("keine-datei")
        s.settle()

        def stored():
            o = s.c.call("get-object-compact", space_id=s.space_id, object_id=target,
                         property_keys=[key])["object"]
            return list(((o.get("properties") or {}).get(key) or {}).get("value") or [])

        def modify(**op):
            return s.c.try_call("objects-modify-property", space_id=s.space_id, object_ids=[target],
                                operations=[dict(property_key=key, **op)])

        everything = list(ids.values())
        plan = s.c.call("quality-plan", space_id=s.space_id, operation="update", object_id=target,
                        data={"properties": [{"key": key, "files": everything}]})
        s.check("quality-plan accepts real files of every kind", plan.get("status") == "ready", plan)

        st, msg = modify(add=[ids["pdf"]])
        s.settle()
        s.check("add links a PDF", st == "ok" and stored() == [ids["pdf"]], (msg, stored()))

        rest = [i for k, i in ids.items() if k != "pdf"]
        st, msg = modify(add=rest + [ids["pdf"]])
        s.settle()
        now = stored()
        s.check("add keeps the existing link and adds the rest without duplicates",
                st == "ok" and sorted(now) == sorted(everything) and len(now) == len(set(now)), (msg, now))

        st, msg = modify(remove=[ids["image"]])
        s.settle()
        s.check("remove drops only that file",
                st == "ok" and sorted(stored()) == sorted(i for i in everything if i != ids["image"]),
                (msg, stored()))

        st, msg = modify(set=[ids["image"], ids["pdf"]])
        s.settle()
        s.check("set replaces the list", st == "ok" and sorted(stored()) == sorted([ids["image"], ids["pdf"]]),
                (msg, stored()))

        st, msg = s.c.try_call("update-object-compact", space_id=s.space_id, object_id=target,
                               properties=[{"key": key, "files": [ids["audio"]]}])
        s.settle()
        s.check("update-object-compact sets a files property", st == "ok" and stored() == [ids["audio"]],
                (msg, stored()))

        before = stored()
        st, msg = modify(add=[other])
        s.settle()
        s.check("a page is still refused as a file, nothing written",
                st == "err" and "non-file object" in msg and stored() == before, (msg[:200], stored()))

        st, msg = modify(set=[])
        s.settle()
        s.check("an empty list clears it", st == "ok" and stored() == [], (msg, stored()))
    finally:
        s.remove_shared(f"in/{staging.name}")
        if staging.exists():
            for p in staging.iterdir():
                p.unlink(missing_ok=True)
            staging.rmdir()
