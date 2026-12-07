"""把红果 App 的取流响应落成本地桥接文件，供真果鉴直接读取播放地址。

用法：
    mitmdump -s scripts/capture/hg_media_capture.py --listen-host 0.0.0.0 --listen-port 8080

环境变量：
    HG_BRIDGE_OUT   桥接文件路径，默认 %APPDATA%\\真果鉴\\真果鉴\\hongguo-media-bridge.json
    HG_CAPTURE_DIR  抓包留档目录（可选），写入 requests.jsonl 便于比对签名头
"""

import json
import os
import time

from mitmproxy import ctx, http

VIDEO_PATH_HINTS = ("/novel/player/multi_video_model/", "/novel/player/video_model/")
SIGN_HEADERS = ("x-argus", "x-ladon", "x-gorgon", "x-helios", "x-medusa", "x-khronos", "x-ss-stub")


def _default_bridge_path():
    base = os.environ.get("APPDATA") or os.path.expanduser("~")
    return os.path.join(base, "真果鉴", "真果鉴", "hongguo-media-bridge.json")


BRIDGE_PATH = os.environ.get("HG_BRIDGE_OUT") or _default_bridge_path()
CAPTURE_DIR = os.environ.get("HG_CAPTURE_DIR") or ""


def _load_bridge():
    try:
        with open(BRIDGE_PATH, "r", encoding="utf-8") as handle:
            state = json.load(handle)
        if isinstance(state, dict) and isinstance(state.get("items"), dict):
            return state
    except (OSError, ValueError):
        pass
    return {"version": 1, "items": {}}


def _save_bridge(state):
    directory = os.path.dirname(BRIDGE_PATH)
    if directory:
        os.makedirs(directory, exist_ok=True)
    temporary = BRIDGE_PATH + ".tmp"
    with open(temporary, "w", encoding="utf-8") as handle:
        json.dump(state, handle, ensure_ascii=False)
    os.replace(temporary, BRIDGE_PATH)


def _append_capture(record):
    if not CAPTURE_DIR:
        return
    os.makedirs(CAPTURE_DIR, exist_ok=True)
    with open(os.path.join(CAPTURE_DIR, "requests.jsonl"), "a", encoding="utf-8") as handle:
        handle.write(json.dumps(record, ensure_ascii=False) + "\n")


def _model_of(entry):
    if not isinstance(entry, dict):
        return None
    model = entry.get("video_model")
    if isinstance(model, str):
        try:
            model = json.loads(model)
        except ValueError:
            return None
    return model if isinstance(model, dict) and model else None


def response(flow: http.HTTPFlow) -> None:
    if not flow.response or flow.response.status_code != 200:
        return
    path = flow.request.path
    if not any(hint in path for hint in VIDEO_PATH_HINTS):
        return
    headers = {key: len(flow.request.headers.get(key, "")) for key in SIGN_HEADERS}
    raw = flow.response.get_text(strict=False) or ""
    record = {
        "time": time.strftime("%Y-%m-%dT%H:%M:%S"),
        "host": flow.request.pretty_host,
        "path": path,
        "status": flow.response.status_code,
        "requestBytes": len(flow.request.raw_content or b""),
        "responseBytes": len(raw.encode("utf-8", "replace")),
        "signHeaderBytes": headers,
    }
    _append_capture(record)
    if not raw.strip():
        ctx.log.warn("取流响应为空包 %s%s" % (flow.request.pretty_host, path))
        return
    try:
        payload = json.loads(raw)
    except ValueError:
        ctx.log.warn("取流响应不是 JSON：%s" % record["path"])
        return
    data = payload.get("data")
    if not isinstance(data, dict) or not data:
        ctx.log.info("取流响应无 data：code=%s" % payload.get("code"))
        return
    state = _load_bridge()
    stored = 0
    now = time.time()
    for video_id, entry in data.items():
        model = _model_of(entry)
        if not model:
            continue
        expire_at = ""
        try:
            expire = int(entry.get("expire_time") or 0)
        except (TypeError, ValueError):
            expire = 0
        if expire > 0:
            expire_at = time.strftime("%Y-%m-%dT%H:%M:%S", time.localtime(expire))
        state["items"][video_id] = {
            "model": model,
            "capturedAt": time.strftime("%Y-%m-%dT%H:%M:%S"),
            "expireAt": expire_at,
            "capturedUnix": now,
        }
        stored += 1
    if not stored:
        return
    state["updatedAt"] = time.strftime("%Y-%m-%dT%H:%M:%S")
    state["source"] = flow.request.pretty_host
    _save_bridge(state)
    ctx.log.info("已写入 %d 集播放信息 → %s" % (stored, BRIDGE_PATH))
