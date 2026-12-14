import socket
import tempfile
import threading
import time
import unittest
from pathlib import Path
from unittest import mock

import capacity
import proxy_server as proxy
import recovery_policy
import vpngate_manager as manager


class NetworkStabilityOptimizationTests(unittest.TestCase):
    def setUp(self):
        proxy.purge_dns_cache()
        proxy._tun_dns_servers.clear()
        proxy._dns_server_penalties.clear()
        proxy._dns_bg_refreshing.clear()

    def tearDown(self):
        proxy.purge_dns_cache()
        proxy._tun_dns_servers.clear()
        proxy._dns_server_penalties.clear()
        proxy._dns_bg_refreshing.clear()

    def test_dns_unresponsive_pushed_server_is_demoted_for_subsequent_queries(self):
        proxy.register_tun_dns_servers("tun120", ["10.211.254.254"])
        proxy.register_tun_dns_servers("tun121", ["10.211.254.254"])
        calls: list[tuple[str, str, str]] = []

        def fake_query(host, qtype, server, timeout, device):
            calls.append((host, server, device))
            if server == "10.211.254.254":
                return None
            return "203.0.113.10" if host == "a.example" else "203.0.113.11"

        with mock.patch.dict(proxy.os.environ, {"OPENVPN_TUN_DNS": "8.8.8.8,1.1.1.1"}), \
             mock.patch.object(proxy, "dns_query_over_tun0", side_effect=fake_query):
            self.assertEqual(proxy.resolve_dns_over_tun0("a.example", device="tun120"), "203.0.113.10")
            # 第一次失败后，10.211.254.254 已被降权至末尾，但 tun121 不受影响
            self.assertEqual(proxy.get_tun_dns_servers("tun120")[0], "8.8.8.8")
            self.assertEqual(proxy.get_tun_dns_servers("tun120")[-1], "10.211.254.254")
            self.assertEqual(proxy.get_tun_dns_servers("tun121")[0], "10.211.254.254")

            # 第二次查询新域名直接命中 8.8.8.8，不再白等 10.211.254.254 超时
            self.assertEqual(proxy.resolve_dns_over_tun0("b.example", device="tun120"), "203.0.113.11")

        b_calls = [srv for host, srv, _ in calls if host == "b.example"]
        self.assertEqual(b_calls, ["8.8.8.8"])

        # 清理隧道 DNS 时同时清空该设备的降权记录
        proxy.clear_tun_dns_servers("tun120")
        proxy.register_tun_dns_servers("tun120", ["10.211.254.254"])
        self.assertEqual(proxy.get_tun_dns_servers("tun120")[0], "10.211.254.254")

    def test_dns_stale_while_revalidate_returns_immediately_and_refreshes_async(self):
        now = time.time()
        proxy._dns_cache["tun120|swr.example"] = ("198.51.100.1", now - proxy.DNS_CACHE_TTL - 30)
        refreshed = threading.Event()

        def fake_query(host, qtype, server, timeout, device):
            refreshed.set()
            return "198.51.100.2"

        with mock.patch.object(proxy, "get_tun_dns_servers", return_value=["8.8.8.8"]), \
             mock.patch.object(proxy, "dns_query_over_tun0", side_effect=fake_query):
            ip = proxy.resolve_dns_over_tun0("swr.example", device="tun120")
            self.assertEqual(ip, "198.51.100.1")
            self.assertTrue(refreshed.wait(timeout=2.0))
            deadline = time.monotonic() + 2.0
            while time.monotonic() < deadline:
                if proxy._dns_cache.get("tun120|swr.example", ("", 0))[0] == "198.51.100.2":
                    break
                time.sleep(0.02)
            self.assertEqual(proxy._dns_cache["tun120|swr.example"][0], "198.51.100.2")

    def test_dns_defaults_and_tcp_nodelay_preserve_bindtodevice(self):
        self.assertGreaterEqual(proxy.DNS_QUERY_TIMEOUT, 1.5)
        self.assertGreaterEqual(proxy.DNS_TOTAL_TIMEOUT, 4.0)
        upstream = mock.MagicMock()
        with mock.patch.object(proxy, "resolve_dns_over_tun0", return_value="203.0.113.7"), \
             mock.patch.object(proxy.socket, "getaddrinfo", return_value=[(socket.AF_INET, socket.SOCK_STREAM, 0, "", ("203.0.113.7", 443))]), \
             mock.patch.object(proxy.socket, "socket", return_value=upstream), \
             mock.patch.object(socket, "SO_BINDTODEVICE", 25, create=True):
            sock = proxy.create_connection(("example.com", 443), device="tun120")
        self.assertIs(sock, upstream)
        self.assertIn(mock.call(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1), upstream.setsockopt.call_args_list)
        upstream.setsockopt.assert_called_with(socket.SOL_SOCKET, 25, b"tun120")

    def test_openvpn_command_adds_mssfix_and_ignores_aggressive_pushed_ping_restart(self):
        with tempfile.TemporaryDirectory() as root:
            cfg = Path(root) / "node.ovpn"
            cfg.write_text("client\nproto udp\nremote 198.51.100.10 1194\n", encoding="utf-8")
            cmd_long = manager.openvpn_command(str(cfg), route_nopull=True, dev="tun120", keep_alive=True)
            cmd_probe = manager.openvpn_command(str(cfg), route_nopull=True, dev="tun99", keep_alive=False)

        self.assertIn("--mssfix", cmd_long)
        self.assertIn("1360", cmd_long)
        self.assertIn("--persist-tun", cmd_long)
        self.assertIn("--persist-key", cmd_long)
        self.assertIn("--keepalive", cmd_long)
        # 必须忽略服务端推送的 ping-restart，但绝不能忽略 ping 心跳（否则 SoftEther 会按 10s 空闲踢断隧道）
        joined = " ".join(cmd_long)
        self.assertIn("--pull-filter ignore ping-restart", joined)
        self.assertNotIn("--pull-filter ignore ping ", joined)
        self.assertIn("--keepalive 3 45", joined)
        self.assertIn("--mssfix 1360", " ".join(cmd_probe))
        self.assertNotIn("--persist-tun", cmd_probe)

    def test_quality_score_and_ranking_prefer_udp_high_speed_light_load_nodes(self):
        now = 2000.0
        udp_fast = {
            "id": "JP_198.51.100.1_1194_udp",
            "country_short": "JP",
            "ip_type": "residential",
            "probe_status": "available",
            "config_text": "client",
            "egress_latency_ms": 320,
            "probed_at": now - 20,
            "speed": 150_000_000,
            "sessions": 10,
        }
        tcp_congested = {
            "id": "JP_198.51.100.2_443_tcp",
            "country_short": "JP",
            "ip_type": "residential",
            "probe_status": "available",
            "config_text": "client",
            "egress_latency_ms": 320,
            "probed_at": now - 20,
            "speed": 3_000_000,
            "sessions": 95,
        }
        s_udp = recovery_policy.node_quality_score(udp_fast, now=now)
        s_tcp = recovery_policy.node_quality_score(tcp_congested, now=now)
        self.assertGreater(s_udp["score"], s_tcp["score"] + 10.0)
        self.assertIn("proto:udp", s_udp["reasons"])
        self.assertIn("speed:high", s_udp["reasons"])
        self.assertIn("load:heavy", s_tcp["reasons"])

        ranked = recovery_policy.rank_candidates([tcp_congested, udp_fast], "JP", recovery_policy.DEFAULTS, now)
        self.assertEqual(ranked[0]["id"], udp_fast["id"])

        with mock.patch.object(manager, "read_nodes", return_value=[udp_fast]), \
             mock.patch.object(manager, "reserved_slot_candidate_ids", return_value=set()), \
             mock.patch.object(manager, "active_openvpn_node_id", ""), \
             mock.patch.object(manager.main_assignment_coordinator, "reserved_candidate_ids", return_value=set()):
            exported = manager.safe_candidate_snapshot()
        self.assertEqual(len(exported), 1)
        self.assertGreater(exported[0]["quality_score"], 70.0)
        self.assertIn("proto:udp", exported[0]["quality_reasons"])
        self.assertEqual(exported[0]["proto"], "udp")

    def test_background_scan_yields_on_1vcpu_when_user_traffic_or_load_is_high(self):
        busy_load = capacity.HostFacts(458 * 1048576, 160 * 1048576, 1, 1.25)
        idle_facts = capacity.HostFacts(458 * 1048576, 160 * 1048576, 1, 0.85)
        self.assertFalse(capacity.background_scan_allowed(busy_load, active_proxy_conns=5))
        self.assertFalse(capacity.background_scan_allowed(idle_facts, active_proxy_conns=65))
        self.assertTrue(capacity.background_scan_allowed(idle_facts, active_proxy_conns=25))

        existing = [{"id": f"n-{i}", "probe_status": "available", "probed_at": time.time()} for i in range(85)]
        probe = mock.Mock(side_effect=lambda batch: [{**n, "probe_status": "unavailable"} for n in batch])
        with mock.patch.object(manager, "TARGET_VALID_POOL_SIZE", 200), \
             mock.patch.object(manager, "MAX_VALID_POOL_SIZE", 200), \
             mock.patch.object(manager, "active_openvpn_running", return_value=True), \
             mock.patch.object(manager.capacity, "read_host_facts", return_value=idle_facts), \
             mock.patch.object(manager.proxy_server.proxy_capacity, "snapshot", return_value={"active": 70}):
            _, _, stats = manager.replenish_valid_pool(
                existing,
                [{"id": f"new-{i}"} for i in range(5)],
                {},
                probe,
                bounded=True,
                fresh_ids={n["id"] for n in existing},
            )
        # 保底允许低速串行探测 2 个高优候选后让路，避免单核长期 0 探测饿死候选池
        self.assertEqual(stats["tested"], 2)
        self.assertEqual(stats["stop_reason"], "resource_pressure")

    def test_dns_enodev_short_circuits_remaining_servers_without_penalizing(self):
        """网卡 ENODEV (3004) 必须立即中止后续 DNS 服务器循环，且不得误降权正常公共 DNS。"""
        proxy._dns_server_penalties.clear()
        calls: list[str] = []

        class EnodevSocket:
            def setsockopt(self, *_args):
                raise OSError(19, "No such device")

            def close(self):
                pass

        with mock.patch.object(proxy.socket, "socket", side_effect=lambda *a, **k: (calls.append("sock"), EnodevSocket())[1]), \
             mock.patch.object(proxy.socket, "SO_BINDTODEVICE", 25, create=True), \
             mock.patch.object(proxy, "diagnostic") as diag:
            res = proxy._query_dns_servers(
                "example.com",
                ["10.211.254.254", "8.8.8.8", "1.1.1.1"],
                [1, 28],
                time.monotonic() + 4.0,
                "tun139",
            )
        self.assertIsNone(res)
        # 第一个服务器遇到 ENODEV 后立即熔断，绝不继续尝试 8.8.8.8 / 1.1.1.1 或 AAAA
        self.assertEqual(len(calls), 1)
        self.assertEqual(diag.call_count, 1)
        self.assertEqual(proxy._dns_server_penalties, {})

    def test_tee_rotates_log_when_exceeding_max_bytes(self):
        import io
        import tempfile
        with tempfile.TemporaryDirectory() as root:
            log_path = Path(root) / "vpngate.log"
            fake_out = io.StringIO()
            with mock.patch.object(manager.sys, "stdout", fake_out):
                tee = manager.Tee(str(log_path), max_bytes=64 * 1024)
                chunk = "x" * (40 * 1024)
                tee.write(chunk)
                self.assertFalse((Path(root) / "vpngate.log.1").exists())
                tee.write(chunk)
                self.assertTrue((Path(root) / "vpngate.log.1").exists())
                self.assertEqual(log_path.stat().st_size, 0)
                tee.write("after-rotate\n")
                tee.file.close()
            self.assertIn("after-rotate", log_path.read_text(encoding="utf-8"))

    def test_main_jitter_triggers_single_event_within_window(self):
        with manager._main_jitter_lock:
            manager._main_jitter_timestamps.clear()
            manager._last_main_jitter_alert_at = 0.0
        with mock.patch.object(manager, "recovery_event") as rec, \
             mock.patch.object(manager, "log_to_json"):
            self.assertFalse(manager._record_main_jitter(1000.0))
            self.assertFalse(manager._record_main_jitter(1100.0))
            self.assertTrue(manager._record_main_jitter(1200.0))
            # 同一窗口内不重复刷屏告警
            self.assertFalse(manager._record_main_jitter(1250.0))
        rec.assert_called_once_with("main", "egress_jitter", recent_failures=3, window_seconds=900)

    def test_read_nodes_uses_mtime_cache_and_invalidates_on_write(self):
        import tempfile
        with tempfile.TemporaryDirectory() as root:
            nodes_file = Path(root) / "nodes.json"
            bl_file = Path(root) / "blacklist.json"
            with mock.patch.object(manager, "NODES_FILE", nodes_file), \
                 mock.patch.object(manager, "BLACKLIST_FILE", bl_file):
                manager._invalidate_nodes_read_cache()
                manager.write_json(nodes_file, [{"id": "n1", "country_short": "JP"}])
                manager.write_json(bl_file, {})
                with mock.patch.object(manager, "read_json", wraps=manager.read_json) as spy:
                    first = manager.read_nodes()
                    second = manager.read_nodes()
                    self.assertEqual(len(first), 1)
                    self.assertEqual(len(second), 1)
                    # 第二次应命中缓存，不再重复 read_json
                    first_calls = spy.call_count
                    third = manager.read_nodes()
                    self.assertEqual(len(third), 1)
                    self.assertEqual(spy.call_count, first_calls)
                manager.write_json(nodes_file, [{"id": "n1"}, {"id": "n2"}])
                self.assertEqual(len(manager.read_nodes()), 2)

    def test_openvpn_noise_filter_and_adaptive_collector_delay(self):
        self.assertTrue(manager._is_noisy_openvpn_line(
            "2026-12-14 01:33:02 VERIFY WARNING: depth=0, unable to get certificate CRL: CN=opengw.net",
            route_nopull=True,
        ))
        self.assertTrue(manager._is_noisy_openvpn_line(
            "2026-12-14 01:33:04 Options error: option 'dhcp-option' cannot be used in this context ([PUSH-OPTIONS])",
            route_nopull=True,
        ))
        self.assertFalse(manager._is_noisy_openvpn_line(
            "2026-12-14 01:33:07 Initialization Sequence Completed",
            route_nopull=True,
        ))
        self.assertFalse(manager._is_noisy_openvpn_line(
            "2026-12-14 01:33:07 AUTH: Received control message: AUTH_FAILED",
            route_nopull=True,
        ))

        with mock.patch.object(manager, "active_openvpn_running", return_value=True), \
             mock.patch.object(manager, "get_active_slots", return_value=[0, 1]), \
             mock.patch.object(manager, "get_paused_slots", return_value=set()), \
             mock.patch.object(manager, "slot_process_alive", return_value=True), \
             mock.patch.object(manager, "TARGET_VALID_POOL_SIZE", 200):
            # 有效候选池 >= 80 时自动放宽至 30 分钟
            self.assertEqual(
                manager.collector_retry_delay("Fetched 98 candidates. Tested 12 nodes. Valid pool: 95. Stop: batch_budget."),
                manager.COLLECTOR_HEALTHY_POOL_RETRY_SECONDS,
            )
            # 有效候选池不足 80 时仍维持 10 分钟补池
            self.assertEqual(
                manager.collector_retry_delay("Fetched 98 candidates. Tested 12 nodes. Valid pool: 45. Stop: batch_budget."),
                manager.COLLECTOR_BUSY_RETRY_SECONDS,
            )


if __name__ == "__main__":
    unittest.main()
