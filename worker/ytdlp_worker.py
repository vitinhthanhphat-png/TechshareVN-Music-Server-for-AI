#!/usr/bin/env python3
"""Persistent JSON-line RPC worker wrapping yt-dlp for low-latency queries.

Protocol:
  Request  (stdin):  {"req_id": "...", "action": "...", ...params}\n
  Response (stdout): {"req_id": "...", "ok": true, "data": ...}\n
                  or {"req_id": "...", "ok": false, "error": "..."}\n

All non-RPC output (print/stdout/library noise) is redirected to stderr so the
JSON-line RPC channel stays strictly clean.
"""

from concurrent.futures import ThreadPoolExecutor
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import threading
import urllib.parse


def _init_rpc_stdout():
    """Reserve the real stdout fd exclusively for JSON-line RPC responses."""
    for stream in (sys.stdin, sys.stderr):
        try:
            stream.reconfigure(encoding="utf-8", errors="replace")
        except Exception:
            pass
    try:
        raw_fd = os.dup(1)
        os.dup2(2, 1)
        rpc_out = os.fdopen(raw_fd, "w", encoding="utf-8", newline="\n", buffering=1)
        sys.stdout = sys.stderr
        return rpc_out
    except Exception:
        rpc_out = sys.stdout
        try:
            rpc_out.reconfigure(encoding="utf-8", errors="replace")
        except Exception:
            pass
        sys.stdout = sys.stderr
        return rpc_out


_RPC_OUT = _init_rpc_stdout()
_WRITE_LOCK = threading.Lock()

import yt_dlp  # noqa: E402

DIRECT_EXT = (
    ".mp3", ".aac", ".m3u8", ".m4a", ".ogg", ".opus",
    ".wav", ".flac", ".mp4", ".ts", ".pls",
)

VID_RE = re.compile(r"^[A-Za-z0-9_-]{11}$")
TEST_VIDEO_URL = "https://www.youtube.com/watch?v=jNQXAC9IVRw"


def _can_run(path):
    if not path or not os.path.isfile(path):
        return False
    try:
        r = subprocess.run([path, "--version"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, timeout=5)
        return r.returncode == 0
    except Exception:
        return False


def _detect_js_runtime():
    """Detect runnable deno (preferred) or node for yt-dlp signature solving."""
    exe_dir = os.path.dirname(os.path.abspath(sys.executable))
    candidates = [
        shutil.which("deno"),
        os.path.join(exe_dir, "deno"),
        os.path.join(exe_dir, "deno.exe"),
    ]
    for path in candidates:
        if _can_run(path):
            return "deno", path
    node_path = shutil.which("node")
    if _can_run(node_path):
        return "node", node_path
    return "", ""


JS_RUNTIME, JS_RUNTIME_PATH = _detect_js_runtime()


def _parse_cookies_path():
    args = sys.argv[1:]
    for i, arg in enumerate(args):
        if arg == "--cookies" and i + 1 < len(args):
            return args[i + 1]
        if arg.startswith("--cookies="):
            return arg.split("=", 1)[1]
    env_path = os.environ.get("COOKIES_FILE", "").strip()
    if env_path:
        return env_path
    return "/data/config/cookies.txt"


COOKIES_PATH = _parse_cookies_path()


class _YdlLogger:
    def debug(self, msg):
        pass

    def warning(self, msg):
        text = str(msg or "").strip()
        if text:
            sys.stderr.write(f"WARNING: {text[:300]}\n")
            sys.stderr.flush()

    def error(self, msg):
        text = str(msg or "").strip()
        if text:
            sys.stderr.write(f"ERROR: {text[:300]}\n")
            sys.stderr.flush()


def _base_opts():
    opts = {
        "quiet": True,
        "skip_download": True,
        "noplaylist": True,
        "noprogress": True,
        "color": "no_color",
        "logger": _YdlLogger(),
    }
    if JS_RUNTIME and JS_RUNTIME_PATH:
        opts["js_runtimes"] = {JS_RUNTIME: {"path": JS_RUNTIME_PATH}}
        if JS_RUNTIME == "deno":
            opts["remote_components"] = ["ejs:github"]
    return opts


def _snapshot_cookiefile():
    """Copy cookies.txt into a private temp file so concurrent threads do not
    race and yt-dlp never clobbers the original 0600 cookies.txt file."""
    path = COOKIES_PATH
    if not path:
        return "", False
    try:
        st = os.stat(path)
        if st.st_size <= 0:
            return "", False
        fd, tmp_path = tempfile.mkstemp(prefix="tsvn_cookies_", suffix=".txt")
        try:
            os.chmod(tmp_path, 0o600)
        except Exception:
            pass
        with os.fdopen(fd, "wb") as dst, open(path, "rb") as src:
            shutil.copyfileobj(src, dst)
        return tmp_path, True
    except OSError:
        return "", False


def _cleanup_temp(path):
    if not path:
        return
    try:
        os.unlink(path)
    except OSError:
        pass


def _valid_vid(vid):
    return isinstance(vid, str) and bool(VID_RE.match(vid))


def _ytdlp_version():
    try:
        return str(yt_dlp.version.__version__)
    except Exception:
        return "unknown"


def _send(payload):
    line = json.dumps(payload, ensure_ascii=False, separators=(",", ":"))
    with _WRITE_LOCK:
        _RPC_OUT.write(line + "\n")
        _RPC_OUT.flush()


def _handle_ping(_req):
    cookies_exists = False
    try:
        cookies_exists = bool(COOKIES_PATH) and os.path.isfile(COOKIES_PATH) and os.path.getsize(COOKIES_PATH) > 0
    except OSError:
        cookies_exists = False
    return {
        "ok": True,
        "ytdlp_version": _ytdlp_version(),
        "js_runtime": JS_RUNTIME,
        "deno": JS_RUNTIME == "deno",
        "cookies_exists": cookies_exists,
    }


def _handle_search(req):
    query = str(req.get("q") or "").strip()
    if not query:
        return []
    try:
        n = int(req.get("n") or 20)
    except (TypeError, ValueError):
        n = 20
    n = max(1, min(30, n))

    opts = _base_opts()
    opts["extract_flat"] = True
    tmp_cookie, has_cookie = _snapshot_cookiefile()
    if has_cookie:
        opts["cookiefile"] = tmp_cookie
    try:
        with yt_dlp.YoutubeDL(opts) as ydl:
            info = ydl.extract_info(f"ytsearch{n}:{query}", download=False)
    finally:
        _cleanup_temp(tmp_cookie)

    out = []
    for entry in (info or {}).get("entries") or []:
        if not isinstance(entry, dict):
            continue
        vid = entry.get("id")
        if not _valid_vid(vid):
            continue
        live = entry.get("live_status") == "is_live" or (entry.get("duration") is None)
        out.append({
            "id": vid,
            "title": entry.get("title") or "",
            "channel": entry.get("channel") or entry.get("uploader") or "",
            "duration": int(entry.get("duration") or 0),
            "thumb": f"https://i.ytimg.com/vi/{vid}/mqdefault.jpg",
            "live": bool(live),
        })
    return out


def _handle_related(req):
    vid = str(req.get("id") or "").strip()
    if not _valid_vid(vid):
        return []
    try:
        n = int(req.get("n") or 25)
    except (TypeError, ValueError):
        n = 25
    n = max(1, min(50, n))

    opts = _base_opts()
    opts["extract_flat"] = "in_playlist"
    opts["playlistend"] = 50
    opts.pop("noplaylist", None)
    tmp_cookie, has_cookie = _snapshot_cookiefile()
    if has_cookie:
        opts["cookiefile"] = tmp_cookie
    try:
        with yt_dlp.YoutubeDL(opts) as ydl:
            info = ydl.extract_info(
                f"https://www.youtube.com/watch?v={vid}&list=RD{vid}",
                download=False,
            )
    finally:
        _cleanup_temp(tmp_cookie)

    out = []
    for entry in (info or {}).get("entries") or []:
        if not isinstance(entry, dict):
            continue
        item_id = entry.get("id")
        duration = int(entry.get("duration") or 0)
        if not _valid_vid(item_id) or item_id == vid or duration <= 0 or duration > 900:
            continue
        out.append({
            "id": item_id,
            "title": entry.get("title") or "",
            "channel": entry.get("channel") or entry.get("uploader") or "",
            "duration": duration,
            "thumb": f"https://i.ytimg.com/vi/{item_id}/mqdefault.jpg",
            "live": False,
        })
        if len(out) >= n:
            break
    return out


def _extract_headers(obj):
    headers = {}
    raw = obj.get("http_headers") if isinstance(obj, dict) else None
    if isinstance(raw, dict):
        for k, v in raw.items():
            if k is not None and v is not None:
                headers[str(k)] = str(v)
    return headers


def _handle_resolve_audio(req):
    vid = str(req.get("id") or "").strip()
    raw_url = str(req.get("url") or "").strip()

    if not vid:
        if not raw_url:
            raise ValueError("missing id or url")
        parsed = urllib.parse.urlparse(raw_url)
        if parsed.scheme.lower() not in ("http", "https"):
            raise ValueError("only http/https URLs are supported")
        path = parsed.path.lower()
        if path.endswith(DIRECT_EXT):
            return {
                "url": raw_url,
                "title": os.path.basename(path) or raw_url,
                "http_headers": {},
            }
        page = raw_url
    else:
        if not _valid_vid(vid):
            raise ValueError("invalid YouTube video id")
        page = f"https://www.youtube.com/watch?v={vid}"

    fallback_client = bool(req.get("fallback_client"))
    opts = _base_opts()
    tmp_cookie, has_cookie = _snapshot_cookiefile()
    if vid:
        if not fallback_client:
            if not has_cookie:
                opts["extractor_args"] = {"youtube": {"player_client": ["web_safari", "web", "tv"]}}
                opts["format"] = (
                    "bestaudio[protocol^=m3u8]/"
                    "best[protocol^=m3u8][acodec!=none]/"
                    "bestaudio[protocol^=http][protocol!=http_dash_segments][acodec=opus]/"
                    "bestaudio[protocol^=http][protocol!=http_dash_segments]/"
                    "bestaudio/best"
                )
            else:
                opts["extractor_args"] = {"youtube": {"player_client": ["web_safari", "web", "tv", "mweb"]}}
                opts["format"] = (
                    "bestaudio[protocol^=http][protocol!=http_dash_segments][acodec=opus]/"
                    "bestaudio[protocol^=http][protocol!=http_dash_segments]/"
                    "bestaudio[protocol^=m3u8]/"
                    "best[protocol^=m3u8][acodec!=none]/"
                    "bestaudio/best"
                )
        else:
            if not has_cookie:
                opts["extractor_args"] = {"youtube": {"player_client": ["tv", "web", "mweb", "android_vr"]}}
                opts["format"] = (
                    "bestaudio[protocol^=m3u8]/"
                    "best[protocol^=m3u8][acodec!=none]/"
                    "bestaudio[protocol^=http][protocol!=http_dash_segments][ext=m4a]/"
                    "bestaudio[protocol^=http][protocol!=http_dash_segments]/"
                    "18/bestaudio/best"
                )
            else:
                opts["extractor_args"] = {"youtube": {"player_client": ["web_safari", "tv", "mweb"]}}
                opts["format"] = (
                    "bestaudio[protocol^=m3u8]/"
                    "best[protocol^=m3u8][acodec!=none]/"
                    "18/bestaudio/best"
                )
    else:
        opts["format"] = (
            "bestaudio[protocol^=http][protocol!=http_dash_segments][acodec=opus]/"
            "bestaudio[protocol^=http][protocol!=http_dash_segments]/"
            "bestaudio[acodec=opus]/bestaudio/best"
        )
    if has_cookie:
        opts["cookiefile"] = tmp_cookie
    try:
        try:
            with yt_dlp.YoutubeDL(opts) as ydl:
                info = ydl.extract_info(page, download=False)
        except Exception:
            if vid:
                raise
            return {
                "url": page,
                "title": page,
                "http_headers": {},
            }
    finally:
        _cleanup_temp(tmp_cookie)

    stream_url = (info or {}).get("url")
    if not stream_url:
        raise ValueError("no playable audio stream URL returned")
    return {
        "url": stream_url,
        "title": (info or {}).get("title") or page,
        "http_headers": _extract_headers(info),
        "protocol": str((info or {}).get("protocol") or ""),
        "ext": str((info or {}).get("ext") or ""),
        "format_id": str((info or {}).get("format_id") or ""),
    }


def _handle_resolve_video(req):
    vid = str(req.get("id") or "").strip()
    if not _valid_vid(vid):
        raise ValueError("invalid YouTube video id")
    q = str(req.get("q") or "360").strip()
    if q not in ("360", "480", "720"):
        raise ValueError("quality must be 360, 480, or 720")

    fallback_client = bool(req.get("fallback_client"))
    page = f"https://www.youtube.com/watch?v={vid}"
    hls_fmt = f"best[protocol^=m3u8][height<={q}][acodec!=none][vcodec!=none]/best[protocol^=m3u8][height<={q}]"
    progressive_fmt = (
        f"18/best[ext=mp4][height<={q}][acodec!=none][vcodec!=none]/best[height<={q}]"
        if fallback_client
        else (
            f"best[protocol^=http][protocol!=http_dash_segments][ext=mp4][height<={q}][acodec!=none][vcodec!=none]/"
            f"best[ext=mp4][height<={q}][acodec!=none][vcodec!=none]/"
            f"18/best[height<={q}][acodec!=none][vcodec!=none]"
        )
    )
    mux_fmt = (
        f"bestvideo[protocol^=http][protocol!=http_dash_segments][height<={q}][vcodec^=avc1]+bestaudio[protocol^=http][protocol!=http_dash_segments][ext=m4a]/"
        f"bestvideo[protocol^=http][protocol!=http_dash_segments][height<={q}]+bestaudio[protocol^=http][protocol!=http_dash_segments]/"
        f"bestvideo[height<={q}][vcodec^=avc1]+bestaudio[ext=m4a]/"
        f"bestvideo[height<={q}]+bestaudio/best[height<={q}]"
    )

    tmp_cookie, has_cookie = _snapshot_cookiefile()
    try:
        info = None
        if (not has_cookie) or fallback_client:
            opts = _base_opts()
            opts["format"] = hls_fmt
            opts["extractor_args"] = {
                "youtube": {
                    "player_client": ["web_safari", "tv", "web", "mweb"] if fallback_client else ["web_safari"]
                }
            }
            if has_cookie:
                opts["cookiefile"] = tmp_cookie
            try:
                with yt_dlp.YoutubeDL(opts) as ydl:
                    cand = ydl.extract_info(page, download=False)
                if cand and cand.get("url") and not cand.get("requested_formats"):
                    info = cand
            except Exception:
                info = None

        if info is None and (q == "360" or fallback_client):
            opts = _base_opts()
            opts["format"] = progressive_fmt
            opts["extractor_args"] = {
                "youtube": {
                    "player_client": ["tv", "web", "mweb", "android_vr"] if fallback_client else ["web_safari", "web", "tv"]
                }
            }
            if has_cookie:
                opts["cookiefile"] = tmp_cookie
            try:
                with yt_dlp.YoutubeDL(opts) as ydl:
                    cand = ydl.extract_info(page, download=False)
                if cand and cand.get("url") and not cand.get("requested_formats"):
                    info = cand
            except Exception:
                info = None

        if info is None:
            opts = _base_opts()
            opts["format"] = mux_fmt
            opts["extractor_args"] = {
                "youtube": {
                    "player_client": ["tv", "web", "mweb", "android_vr"] if fallback_client else ["web_safari", "web", "tv"]
                }
            }
            if has_cookie:
                opts["cookiefile"] = tmp_cookie
            with yt_dlp.YoutubeDL(opts) as ydl:
                info = ydl.extract_info(page, download=False)
    finally:
        _cleanup_temp(tmp_cookie)

    if not info:
        raise ValueError("failed to extract video info")

    title = info.get("title") or page
    req_formats = info.get("requested_formats")
    if isinstance(req_formats, list) and len(req_formats) >= 2:
        video_fmt = req_formats[0]
        audio_fmt = req_formats[1]
        video_url = video_fmt.get("url") or ""
        audio_url = audio_fmt.get("url") or ""
        if video_url and audio_url:
            headers = _extract_headers(video_fmt) or _extract_headers(info)
            return {
                "mode": "mux",
                "video_url": video_url,
                "audio_url": audio_url,
                "title": title,
                "http_headers": headers,
                "protocol": str(video_fmt.get("protocol") or ""),
                "format_id": f"{video_fmt.get('format_id') or ''}+{audio_fmt.get('format_id') or ''}",
            }

    stream_url = info.get("url") or ""
    if not stream_url:
        raise ValueError("no playable video stream URL returned")
    proto = str(info.get("protocol") or "")
    fmt_id = str(info.get("format_id") or "")
    lower_url = stream_url.lower()
    is_hls = (
        ("m3u8" in proto.lower())
        or (".m3u8" in lower_url)
        or ("hls_playlist" in lower_url)
        or ("manifest.googlevideo.com" in lower_url)
    )
    return {
        "mode": "hls" if is_hls else "progressive",
        "url": stream_url,
        "title": title,
        "http_headers": _extract_headers(info),
        "protocol": proto,
        "format_id": fmt_id,
    }


def _handle_test_cookies(_req):
    tmp_cookie, has_cookie = _snapshot_cookiefile()
    opts = _base_opts()
    opts["extractor_args"] = {"youtube": {"player_client": ["web_safari", "web", "tv"]}}
    opts["format"] = "bestaudio[protocol^=m3u8]/best[protocol^=m3u8][acodec!=none]/bestaudio/best"
    if has_cookie:
        opts["cookiefile"] = tmp_cookie
    try:
        with yt_dlp.YoutubeDL(opts) as ydl:
            info = ydl.extract_info(TEST_VIDEO_URL, download=False)
        return {
            "ok": True,
            "title": (info or {}).get("title") or "",
            "cookies_used": bool(has_cookie),
            "error": "",
        }
    except Exception as exc:
        return {
            "ok": False,
            "title": "",
            "cookies_used": bool(has_cookie),
            "error": str(exc)[:300],
        }
    finally:
        _cleanup_temp(tmp_cookie)


_HANDLERS = {
    "ping": _handle_ping,
    "search": _handle_search,
    "related": _handle_related,
    "resolve_audio": _handle_resolve_audio,
    "resolve_video": _handle_resolve_video,
    "test_cookies": _handle_test_cookies,
}


def _dispatch(req):
    req_id = req.get("req_id", "")
    action = str(req.get("action") or "").strip()
    handler = _HANDLERS.get(action)
    if handler is None:
        _send({"req_id": req_id, "ok": False, "error": f"unknown action: {action}"})
        return
    try:
        data = handler(req)
        _send({"req_id": req_id, "ok": True, "data": data})
    except Exception as exc:
        _send({"req_id": req_id, "ok": False, "error": str(exc)[:500]})


def main():
    with ThreadPoolExecutor(max_workers=4, thread_name_prefix="ytdlp") as executor:
        for raw_line in sys.stdin:
            line = raw_line.strip()
            if not line:
                continue
            try:
                req = json.loads(line)
                if not isinstance(req, dict):
                    raise ValueError("request must be a JSON object")
            except Exception as exc:
                _send({"req_id": "", "ok": False, "error": f"invalid json: {exc}"})
                continue
            executor.submit(_dispatch, req)


if __name__ == "__main__":
    main()
