import selectors
import socket
import threading
import time
import unittest
from unittest import mock

import proxy_server


class HighFDSelector(selectors.BaseSelector):
    """模拟 Linux epoll：接受 FD >= 1024 的对象并在内存队列里驱动读写事件。"""

    def __init__(self) -> None:
        self._map: dict[object, selectors.SelectorKey] = {}
        self.closed = False
        self.max_fd_seen = -1

    def register(self, fileobj, events, data=None):
        fd = fileobj.fileno()
        self.max_fd_seen = max(self.max_fd_seen, fd)
        key = selectors.SelectorKey(fileobj, fd, events, data)
        self._map[fileobj] = key
        return key

    def unregister(self, fileobj):
        return self._map.pop(fileobj)

    def modify(self, fileobj, events, data=None):
        key = self._map[fileobj]
        new_key = selectors.SelectorKey(fileobj, key.fd, events, data)
        self._map[fileobj] = new_key
        return new_key

    def select(self, timeout=None):
        ready = []
        for obj, key in list(self._map.items()):
            mask = 0
            if (key.events & selectors.EVENT_READ) and obj.can_read():
                mask |= selectors.EVENT_READ
            if (key.events & selectors.EVENT_WRITE) and obj.can_write():
                mask |= selectors.EVENT_WRITE
            if mask:
                ready.append((key, mask))
        return ready

    def get_map(self):
        return self._map

    def close(self):
        self.closed = True
        self._map.clear()


class FakeHighFDSocket:
    def __init__(self, fd: int, incoming: list[bytes], max_send: int = 7) -> None:
        self._fd = fd
        self._incoming = list(incoming)
        self.sent = bytearray()
        self.max_send = max_send
        self.shutdown_wr = False
        self.blocking = True

    def fileno(self) -> int:
        return self._fd

    def setblocking(self, flag: bool) -> None:
        self.blocking = flag

    def can_read(self) -> bool:
        return True

    def can_write(self) -> bool:
        return True

    def recv(self, size: int) -> bytes:
        if not self._incoming:
            return b""
        return self._incoming.pop(0)

    def send(self, data: bytearray | bytes) -> int:
        chunk = bytes(data[: self.max_send])
        self.sent.extend(chunk)
        return len(chunk)

    def shutdown(self, how: int) -> None:
        if how == socket.SHUT_WR:
            self.shutdown_wr = True


class ProxyRelayTests(unittest.TestCase):
    def test_relay_handles_high_fd_above_1024_partial_writes_and_half_close(self):
        left = FakeHighFDSocket(2048, [b"hello-world-from-left", b"-part2"])
        right = FakeHighFDSocket(4096, [b"reply-from-right"])
        created: list[HighFDSelector] = []

        def factory():
            sel = HighFDSelector()
            created.append(sel)
            return sel

        reason = proxy_server.relay(
            left, right, idle_timeout=1.0, high_water=4096, selector_factory=factory
        )
        self.assertEqual(reason, "eof")
        self.assertEqual(bytes(right.sent), b"hello-world-from-left-part2")
        self.assertEqual(bytes(left.sent), b"reply-from-right")
        self.assertTrue(left.shutdown_wr)
        self.assertTrue(right.shutdown_wr)
        self.assertEqual(len(created), 1)
        self.assertTrue(created[0].closed)
        self.assertGreaterEqual(created[0].max_fd_seen, 4096)

    def test_relay_real_sockets_bidirectional_half_close_and_large_payload(self):
        c_left, r_left = socket.socketpair()
        r_right, c_right = socket.socketpair()
        payload_lr = b"A" * 180_000
        payload_rl = b"B" * 140_000
        received_right = bytearray()
        received_left = bytearray()

        def read_all(sock: socket.socket, out: bytearray) -> None:
            while True:
                chunk = sock.recv(16384)
                if not chunk:
                    return
                out.extend(chunk)

        relay_result: list[str] = []
        t_relay = threading.Thread(
            target=lambda: relay_result.append(
                proxy_server.relay(r_left, r_right, idle_timeout=5.0, high_water=16384)
            )
        )
        t_read_r = threading.Thread(target=read_all, args=(c_right, received_right))
        t_read_l = threading.Thread(target=read_all, args=(c_left, received_left))
        t_relay.start()
        t_read_r.start()
        t_read_l.start()

        try:
            c_left.sendall(payload_lr)
            c_left.shutdown(socket.SHUT_WR)
            c_right.sendall(payload_rl)
            c_right.shutdown(socket.SHUT_WR)

            t_read_r.join(timeout=5)
            t_read_l.join(timeout=5)
            t_relay.join(timeout=5)
        finally:
            for s in (c_left, r_left, r_right, c_right):
                s.close()

        self.assertEqual(bytes(received_right), payload_lr)
        self.assertEqual(bytes(received_left), payload_rl)
        self.assertEqual(relay_result, ["eof"])

    def test_relay_idle_timeout_returns_reason_and_closes_selector(self):
        c_left, r_left = socket.socketpair()
        r_right, c_right = socket.socketpair()
        try:
            t0 = time.monotonic()
            reason = proxy_server.relay(r_left, r_right, idle_timeout=0.15)
            dt = time.monotonic() - t0
            self.assertEqual(reason, "idle_timeout")
            self.assertGreaterEqual(dt, 0.1)
        finally:
            for s in (c_left, r_left, r_right, c_right):
                s.close()

    def test_relay_concurrent_connections(self):
        results: list[str] = []
        errors: list[Exception] = []
        lock = threading.Lock()

        def run_one(idx: int) -> None:
            c_left, r_left = socket.socketpair()
            r_right, c_right = socket.socketpair()
            try:
                t = threading.Thread(
                    target=lambda: results.append(proxy_server.relay(r_left, r_right, idle_timeout=5.0))
                )
                t.start()
                msg = f"msg-{idx}-".encode() * 512
                c_left.sendall(msg)
                c_left.shutdown(socket.SHUT_WR)
                got = bytearray()
                while len(got) < len(msg):
                    chunk = c_right.recv(4096)
                    if not chunk:
                        break
                    got.extend(chunk)
                c_right.sendall(b"ok")
                c_right.shutdown(socket.SHUT_WR)
                reply = c_left.recv(16)
                t.join(timeout=5)
                if bytes(got) != msg or reply != b"ok":
                    with lock:
                        errors.append(AssertionError(f"mismatch on {idx}"))
            finally:
                for s in (c_left, r_left, r_right, c_right):
                    s.close()

        threads = [threading.Thread(target=run_one, args=(i,)) for i in range(16)]
        for t in threads:
            t.start()
        for t in threads:
            t.join(timeout=10)
        self.assertEqual(errors, [])
        self.assertEqual(len(results), 16)
        self.assertTrue(all(r == "eof" for r in results))


class ProxyIsolationAndRegistryTests(unittest.TestCase):
    def test_dynamic_empty_device_refuses_fallback_to_tun0(self):
        with self.assertRaises(OSError) as ctx:
            proxy_server.resolve_device(lambda: "")
        self.assertIn("ERR_ROUTE_DEV_NOT_FOUND", str(ctx.exception))

        with self.assertRaises(OSError):
            proxy_server.resolve_device("", strict=True)

        with self.assertRaises(OSError):
            proxy_server.resolve_device("tun0;rm -rf /", strict=True)

    def test_dns_cache_lru_evicts_oldest_without_wiping_other_tunnels(self):
        with proxy_server._dns_cache_lock:
            proxy_server._dns_cache.clear()
        with mock.patch.object(proxy_server, "DNS_CACHE_MAX", 3), \
                mock.patch.object(proxy_server, "dns_query_over_tun0", side_effect=lambda h, *a, **k: f"10.0.0.{h[1]}"):
            self.assertEqual(proxy_server.resolve_dns_over_tun0("a1.example", device="tun120"), "10.0.0.1")
            self.assertEqual(proxy_server.resolve_dns_over_tun0("a2.example", device="tun121"), "10.0.0.2")
            self.assertEqual(proxy_server.resolve_dns_over_tun0("a3.example", device="tun122"), "10.0.0.3")
            # Touch a1 so a2 becomes LRU
            self.assertEqual(proxy_server.resolve_dns_over_tun0("a1.example", device="tun120"), "10.0.0.1")
            self.assertEqual(proxy_server.resolve_dns_over_tun0("a4.example", device="tun123"), "10.0.0.4")
            with proxy_server._dns_cache_lock:
                keys = set(proxy_server._dns_cache.keys())
            self.assertIn("tun120|a1.example", keys)
            self.assertIn("tun122|a3.example", keys)
            self.assertIn("tun123|a4.example", keys)
            self.assertNotIn("tun121|a2.example", keys)

    def test_conn_registry_generation_drain_and_isolation(self):
        reg = proxy_server.ConnRegistry()
        s1_a, s1_b = socket.socketpair()
        s2_a, s2_b = socket.socketpair()
        try:
            gen0 = reg.add(s1_a)
            self.assertEqual(gen0, 0)
            old_gen = reg.advance_generation()
            self.assertEqual(old_gen, 0)
            gen1 = reg.add(s2_a)
            self.assertEqual(gen1, 1)

            # Natural drain when old gen disconnects before timeout
            def release_old():
                time.sleep(0.08)
                reg.discard(s1_a)

            threading.Thread(target=release_old, daemon=True).start()
            stats = reg.drain_generation(old_gen, timeout=1.0)
            self.assertEqual(stats, {"initial": 1, "drained": 1, "force_closed": 0})
            self.assertEqual(reg.active_count(gen1), 1)

            # Forced close on timeout only affects target generation
            old_gen2 = reg.advance_generation()
            stats2 = reg.drain_generation(old_gen2, timeout=0.05)
            self.assertEqual(stats2["force_closed"], 1)
            self.assertEqual(reg.active_count(), 0)
        finally:
            for s in (s1_a, s1_b, s2_a, s2_b):
                try:
                    s.close()
                except OSError:
                    pass


if __name__ == "__main__":
    unittest.main()
