"""Tunnels connections from a unix socket to a TCP host.

Bazel's gRPC client ignores HTTPS_PROXY, and --remote_proxy accepts only a
unix socket. If HTTPS_PROXY is set, each connection goes through it with HTTP
CONNECT. If not, each connection goes directly to the host. The forwarder
copies bytes without reading them, so TLS stays end to end between Bazel and
the cluster.

If another forwarder already answers on SOCKET_PATH, this one exits, so it is
safe to start it again. A socket that nobody answers on is replaced.

Usage: forwarder.py SOCKET_PATH HOST:PORT
"""

import asyncio
import base64
import os
import socket
import sys
from urllib.parse import unquote, urlparse


def proxy_from_env():
    raw = os.environ.get("HTTPS_PROXY") or os.environ.get("https_proxy")
    if not raw:
        return None
    proxy = urlparse(raw if "://" in raw else "http://" + raw)
    auth = None
    if proxy.username:
        creds = f"{unquote(proxy.username)}:{unquote(proxy.password or '')}"
        auth = base64.b64encode(creds.encode()).decode()
    return proxy.hostname, proxy.port or 80, auth


async def pipe(reader, writer):
    try:
        while data := await reader.read(65536):
            writer.write(data)
            await writer.drain()
    finally:
        writer.close()


async def open_tunnel(target, proxy):
    host, port = target.rsplit(":", 1)
    if proxy is None:
        return await asyncio.open_connection(host, int(port))
    proxy_host, proxy_port, auth = proxy
    reader, writer = await asyncio.open_connection(proxy_host, proxy_port)
    request = f"CONNECT {target} HTTP/1.1\r\nHost: {target}\r\n"
    if auth:
        request += f"Proxy-Authorization: Basic {auth}\r\n"
    writer.write((request + "\r\n").encode())
    await writer.drain()
    head = await reader.readuntil(b"\r\n\r\n")
    status = head.split(b"\r\n", 1)[0].decode(errors="replace")
    if status.split(" ")[1:2] != ["200"]:
        writer.close()
        raise ConnectionError(f"proxy refused CONNECT {target}: {status}")
    return reader, writer


async def handle(client_reader, client_writer, target, proxy):
    try:
        reader, writer = await open_tunnel(target, proxy)
        await asyncio.gather(pipe(client_reader, writer), pipe(reader, client_writer))
    except Exception as e:
        print(f"forwarder: {e!r}", file=sys.stderr, flush=True)
        client_writer.close()


async def main():
    socket_path, target = sys.argv[1], sys.argv[2]
    proxy = proxy_from_env()
    if os.path.exists(socket_path):
        probe = socket.socket(socket.AF_UNIX)
        try:
            probe.connect(socket_path)
            print(f"forwarder: already running on {socket_path}", file=sys.stderr, flush=True)
            return
        except OSError:
            os.unlink(socket_path)
        finally:
            probe.close()
    server = await asyncio.start_unix_server(
        lambda r, w: handle(r, w, target, proxy), path=socket_path
    )
    async with server:
        await server.serve_forever()


asyncio.run(main())
