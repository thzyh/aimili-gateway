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
        busy_load = capacity.HostFacts(458 * 1048576, 160 * 1048576, 1, 1.05)
        idle_facts = capacity.HostFacts(458 * 1048576, 160 * 1048576, 1, 0.25)
        self.assertFalse(capacity.background_scan_allowed(busy_load, active_proxy_conns=5))
        self.assertFalse(capacity.background_scan_allowed(idle_facts, active_proxy_conns=25))
        self.assertTrue(capacity.background_scan_allowed(idle_facts, active_proxy_conns=5))

        existing = [{"id": f"n-{i}", "probe_status": "available", "probed_at": time.time()} for i in range(45)]
        probe = mock.Mock()
        with mock.patch.object(manager, "TARGET_VALID_POOL_SIZE", 200), \
             mock.patch.object(manager, "MAX_VALID_POOL_SIZE", 200), \
             mock.patch.object(manager, "active_openvpn_running", return_value=True), \
             mock.patch.object(manager.capacity, "read_host_facts", return_value=idle_facts), \
             mock.patch.object(manager.proxy_server.proxy_capacity, "snapshot", return_value={"active": 35}):
            _, _, stats = manager.replenish_valid_pool(
                existing, [{"id": "new-1"}], {}, probe, bounded=True, fresh_ids={n["id"] for n in existing}
            )
        probe.assert_not_called()
        self.assertEqual(stats["stop_reason"], "resource_pressure")


if __name__ == "__main__":
    unittest.main()
