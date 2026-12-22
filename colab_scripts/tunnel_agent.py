#!/usr/bin/env python3
"""
Lightweight reverse-dial tunnel agent running inside Colab.
Connects outbound to ColabUI Go server (/api/tunnel/control + /api/tunnel/data)
and bridges each requested stream to local ComfyUI (127.0.0.1:8188).
Zero third-party dependencies; auto-reconnects across Go server restarts.
"""
import os
import socket
import ssl
import sys
import threading
import time
import urllib.parse

PUBLIC_URL = os.environ["TUNNEL_PUBLIC_URL"].rstrip("/")
ACCOUNT = os.environ["TUNNEL_ACCOUNT"]
SID = os.environ["TUNNEL_SID"]
TOKEN = os.environ["TUNNEL_TOKEN"]
LOCAL_HOST = os.environ.get("TUNNEL_LOCAL_HOST", "127.0.0.1")
LOCAL_PORT = int(os.environ.get("TUNNEL_LOCAL_PORT", "8188"))


def parse_target():
    u = urllib.parse.urlparse(PUBLIC_URL)
    use_ssl = u.scheme == "https"
    host = u.hostname
    port = u.port or (443 if use_ssl else 80)
    base_path = u.path.rstrip("/")
    host_header = u.netloc
    return use_ssl, host, port, base_path, host_header


def open_remote_socket(use_ssl, host, port, timeout=30):
    raw = socket.create_connection((host, port), timeout=timeout)
    raw.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
    if use_ssl:
        ctx = ssl.create_default_context()
        return ctx.wrap_socket(raw, server_hostname=host)
    return raw


def read_http_headers(sock):
    buf = b""
    while b"\r\n\r\n" not in buf:
        chunk = sock.recv(4096)
        if not chunk:
            break
        buf += chunk
        if len(buf) > 65536:
            break
    head, _, rest = buf.partition(b"\r\n\r\n")
    return head.decode("latin1", errors="replace"), rest


def pump(src, dst):
    try:
        while True:
            data = src.recv(65536)
            if not data:
                break
            dst.sendall(data)
    except Exception:
        pass
    finally:
        try:
            dst.shutdown(socket.SHUT_WR)
        except Exception:
            pass


def handle_dial(cid):
    use_ssl, host, port, base_path, host_header = parse_target()
    remote = None
    local = None
    try:
        local = socket.create_connection((LOCAL_HOST, LOCAL_PORT), timeout=10)
        local.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)

        remote = open_remote_socket(use_ssl, host, port, timeout=15)
        qs = urllib.parse.urlencode({"account": ACCOUNT, "sid": SID, "token": TOKEN, "cid": cid})
        req = (
            f"POST {base_path}/api/tunnel/data?{qs} HTTP/1.1\r\n"
            f"Host: {host_header}\r\n"
            f"Connection: Upgrade\r\n"
            f"Upgrade: colabui-tunnel\r\n"
            f"Content-Length: 0\r\n\r\n"
        )
        remote.sendall(req.encode("ascii"))
        head, rest = read_http_headers(remote)
        if "101 " not in head.splitlines()[0] if head else True:
            return
        remote.settimeout(None)
        local.settimeout(None)
        if rest:
            local.sendall(rest)

        t1 = threading.Thread(target=pump, args=(remote, local), daemon=True)
        t2 = threading.Thread(target=pump, args=(local, remote), daemon=True)
        t1.start()
        t2.start()
        t1.join()
        t2.join()
    except Exception:
        pass
    finally:
        for s in (local, remote):
            if s:
                try:
                    s.close()
                except Exception:
                    pass


def run_control_loop():
    use_ssl, host, port, base_path, host_header = parse_target()
    qs = urllib.parse.urlencode({"account": ACCOUNT, "sid": SID, "token": TOKEN})
    print(f"[tunnel] starting agent for {ACCOUNT}/{SID} -> {PUBLIC_URL}", flush=True)

    while True:
        sock = None
        try:
            sock = open_remote_socket(use_ssl, host, port, timeout=20)
            req = (
                f"GET {base_path}/api/tunnel/control?{qs} HTTP/1.1\r\n"
                f"Host: {host_header}\r\n"
                f"Connection: keep-alive\r\n"
                f"Accept: text/event-stream\r\n\r\n"
            )
            sock.sendall(req.encode("ascii"))
            head, rest = read_http_headers(sock)
            first_line = head.splitlines()[0] if head else ""
            if "200 " not in first_line:
                print(f"[tunnel] control rejected: {first_line}", flush=True)
                time.sleep(3)
                continue

            print(f"[tunnel] connected control stream for {ACCOUNT}/{SID}", flush=True)
            sock.settimeout(60)
            buf = rest
            while True:
                while b"\n" in buf:
                    line, buf = buf.split(b"\n", 1)
                    text = line.decode("utf-8", errors="ignore").strip()
                    if text.startswith("DIAL "):
                        cid = text[5:].strip()
                        if cid:
                            threading.Thread(target=handle_dial, args=(cid,), daemon=True).start()
                chunk = sock.recv(4096)
                if not chunk:
                    break
                buf += chunk
        except Exception as e:
            print(f"[tunnel] control error: {e}", flush=True)
        finally:
            if sock:
                try:
                    sock.close()
                except Exception:
                    pass
        time.sleep(2)


if __name__ == "__main__":
    run_control_loop()
