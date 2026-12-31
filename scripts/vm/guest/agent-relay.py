#!/usr/bin/env python3
"""TCP relay from a shared Docker network address to Peekaboo's loopback agent listener.

The native Peekaboo service listens on 127.0.0.1 only. This relay lets the
template's game container reach it through the Docker bridge gateway while
Peekaboo itself keeps its normal native setup.
"""

import argparse
import asyncio
import contextlib


async def pipe(reader, writer):
    try:
        while True:
            data = await reader.read(65536)
            if not data:
                break
            writer.write(data)
            await writer.drain()
    except (ConnectionError, asyncio.CancelledError):
        pass
    finally:
        with contextlib.suppress(Exception):
            writer.close()


async def handle(client_reader, client_writer, target_host, target_port):
    try:
        target_reader, target_writer = await asyncio.open_connection(target_host, target_port)
    except OSError:
        client_writer.close()
        return
    await asyncio.gather(
        pipe(client_reader, target_writer),
        pipe(target_reader, client_writer),
        return_exceptions=True,
    )


async def main_async(listen_host, listen_port, target_host, target_port):
    def accept(reader, writer):
        asyncio.create_task(handle(reader, writer, target_host, target_port))

    server = await asyncio.start_server(accept, listen_host, listen_port)
    async with server:
        await server.serve_forever()


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--listen", default="0.0.0.0:18788")
    parser.add_argument("--target", default="127.0.0.1:8788")
    args = parser.parse_args()
    host, port = args.listen.rsplit(":", 1)
    target_host, target_port = args.target.rsplit(":", 1)
    asyncio.run(main_async(host, int(port), target_host, int(target_port)))


if __name__ == "__main__":
    main()
