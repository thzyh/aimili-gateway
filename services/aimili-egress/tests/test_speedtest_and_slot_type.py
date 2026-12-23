from __future__ import annotations

import json
import sys
import threading
import time
import unittest
import urllib.request
from pathlib import Path
from unittest import mock

EGRESS_DIR = Path(__file__).resolve().parents[1]
if str(EGRESS_DIR) not in sys.path:
    sys.path.insert(0, str(EGRESS_DIR))

import control_api
import proxy_server
import vpngate_manager as vm


class SpeedtestAndSlotTypeTests(unittest.TestCase):
    def setUp(self) -> None:
        with vm._speedtest_cache_lock:
            vm._speedtest_cache.clear()
        proxy_server.clear_dns_failures("tun122")
        proxy_server.clear_dns_failures("tun139")

    def tearDown(self) -> None:
        with vm._speedtest_cache_lock:
            vm._speedtest_cache.clear()
        proxy_server.clear_dns_failures("tun122")
        proxy_server.clear_dns_failures("tun139")

    def test_managed_slot_snapshot_prefers_live_node_ip_type_over_legacy_slot_map(self) -> None:
        fake_slot = {
            "node_id": "jp-asahi-res",
            "ip": "131.129.255.200",
            "exit_ip": "131.129.255.200",
            "country_short": "JP",
            "country": "Japan",
            "ip_type": "residential",
            "status": "up",
            "egress_ok": True,
            "port": 17930,
            "device": "tun122",
            "latency_ms": 900,
            "egress_checked_at": 1_700_000_000.0,
        }
        with (
            mock.patch.dict(vm.exit_slots, {2: fake_slot}, clear=True),
            mock.patch.object(vm, "get_slot_type_map", return_value={"2": "datacenter"}),
            mock.patch.object(vm, "get_slot_country_map", return_value={"2": "JP"}),
            mock.patch.object(vm, "read_nodes", return_value=[]),
        ):
            snap = vm.managed_slot_snapshot(2)
        self.assertTrue(snap["ok"])
        self.assertEqual(snap["proxy_type"], "residential")
        self.assertEqual(snap["desired_proxy_type"], "datacenter")

    def test_dns_failure_count_respects_sliding_window(self) -> None:
        base = 1_700_000_000.0
        proxy_server.record_dns_failure("tun122", now=base - 1000.0)  # expired (> 900s)
        proxy_server.record_dns_failure("tun122", now=base - 120.0)
        proxy_server.record_dns_failure("tun122", now=base - 30.0)
        self.assertEqual(proxy_server.dns_failure_count("tun122", window_seconds=900.0, now=base), 2)
        proxy_server.clear_dns_failures("tun122")
        self.assertEqual(proxy_server.dns_failure_count("tun122", window_seconds=900.0, now=base), 0)

    def test_speed_diagnosis_matrix(self) -> None:
        self.assertEqual(vm._speed_diagnosis(480, 1_800_000, 0, True), "healthy")
        self.assertEqual(vm._speed_diagnosis(950, 1_800_000, 0, True), "slow")
        self.assertEqual(vm._speed_diagnosis(400, 150_000, 0, True), "slow")
        self.assertEqual(vm._speed_diagnosis(400, 1_800_000, 1, True), "slow")
        self.assertEqual(vm._speed_diagnosis(1700, 1_800_000, 0, True), "congested")
        self.assertEqual(vm._speed_diagnosis(0, 0, 3, None), "congested")
        self.assertEqual(vm._speed_diagnosis(0, 0, 0, False), "congested")
        self.assertEqual(vm._speed_diagnosis(0, 0, 0, None), "")

    def test_run_egress_speedtest_caches_and_guards_memory_and_busy(self) -> None:
        fake_slot = {
            "node_id": "jp-fast-1",
            "status": "up",
            "egress_ok": True,
            "port": 17930,
            "device": "tun122",
        }
        with (
            mock.patch.dict(vm.exit_slots, {2: fake_slot}, clear=True),
            mock.patch.object(vm, "_speedtest_mem_available_bytes", return_value=200 * 1024 * 1024),
            mock.patch.object(
                vm,
                "_run_curl_speedtest",
                return_value={"ok": True, "ttfb_ms": 480, "download_bps": 1_840_000, "bytes": 1_500_000},
            ) as curl_mock,
        ):
            first = vm.speedtest_slot(2)
            self.assertTrue(first["ok"])
            self.assertTrue(first["speedtest_ok"])
            self.assertFalse(first["cached"])
            self.assertEqual(first["ttfb_ms"], 480)
            self.assertEqual(first["download_bps"], 1_840_000)
            self.assertEqual(first["diagnosis"], "healthy")

            # Second call within 15s returns cached measurement without re-running curl
            second = vm.speedtest_slot(2)
            self.assertTrue(second["ok"])
            self.assertTrue(second["cached"])
            self.assertEqual(curl_mock.call_count, 1)

            # Snapshot exposes the cached speedtest fields for the same node_id
            fields = vm._speedtest_fields_for("slot:2", "jp-fast-1", "tun122")
            self.assertEqual(fields["ttfb_ms"], 480)
            self.assertEqual(fields["speed_diagnosis"], "healthy")
            # Switching node_id invalidates old speedtest fields
            other_fields = vm._speedtest_fields_for("slot:2", "jp-other-2", "tun122")
            self.assertNotIn("ttfb_ms", other_fields)

        # Low memory guard rejects new speedtests
        with vm._speedtest_cache_lock:
            vm._speedtest_cache.clear()
        with (
            mock.patch.dict(vm.exit_slots, {2: fake_slot}, clear=True),
            mock.patch.object(vm, "_speedtest_mem_available_bytes", return_value=40 * 1024 * 1024),
        ):
            low = vm.speedtest_slot(2)
            self.assertFalse(low["ok"])
            self.assertEqual(low["error_code"], "low_memory")

        # Busy lock guard rejects concurrent speedtests
        vm._speedtest_lock.acquire()
        try:
            with (
                mock.patch.dict(vm.exit_slots, {2: fake_slot}, clear=True),
                mock.patch.object(vm, "_speedtest_mem_available_bytes", return_value=200 * 1024 * 1024),
            ):
                busy = vm.speedtest_slot(2)
                self.assertFalse(busy["ok"])
                self.assertEqual(busy["error_code"], "speedtest_busy")
        finally:
            vm._speedtest_lock.release()

    def test_control_api_speedtest_routes(self) -> None:
        manager = mock.MagicMock()
        manager.speedtest_slot.return_value = {
            "ok": True,
            "target": "slot:2",
            "node_id": "n2",
            "speedtest_ok": True,
            "ttfb_ms": 420,
            "download_bps": 1_500_000,
            "bytes": 1_500_000,
            "tested_at": time.time(),
            "dns_timeouts_15m": 0,
            "diagnosis": "healthy",
            "cached": False,
        }
        manager.speedtest_standby.return_value = {
            "ok": True,
            "target": "standby:3",
            "node_id": "sb3",
            "speedtest_ok": True,
            "ttfb_ms": 610,
            "download_bps": 900_000,
            "bytes": 1_500_000,
            "tested_at": time.time(),
            "dns_timeouts_15m": 1,
            "diagnosis": "slow",
            "cached": False,
        }
        manager.speedtest_main.return_value = {"ok": False, "error_code": "main_disabled"}
        manager.speedtest_candidate.return_value = {
            "ok": True,
            "target": "candidate:jp-cand-1",
            "node_id": "jp-cand-1",
            "speedtest_ok": True,
            "ttfb_ms": 510,
            "download_bps": 1_320_000,
            "bytes": 1_500_000,
            "tested_at": time.time(),
            "dns_timeouts_15m": 0,
            "diagnosis": "healthy",
            "cached": False,
        }

        server = control_api.create_server(manager, ("127.0.0.1", 0), "tok-speed")
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            port = server.server_address[1]
            for path, payload_body, expected_target in (
                ("/control/v1/slots/2/speedtest", b"{}", "slot:2"),
                ("/control/v1/standbys/3/speedtest", b"{}", "standby:3"),
                ("/control/v1/candidates/speedtest", b'{"candidateId":"jp-cand-1"}', "candidate:jp-cand-1"),
            ):
                req = urllib.request.Request(
                    f"http://127.0.0.1:{port}{path}",
                    data=payload_body,
                    method="POST",
                    headers={"Authorization": "Bearer tok-speed", "Content-Type": "application/json"},
                )
                with urllib.request.urlopen(req, timeout=5) as resp:
                    self.assertEqual(resp.status, 200)
                    body = json.loads(resp.read().decode("utf-8"))
                    self.assertEqual(body["data"]["target"], expected_target)
        finally:
            server.shutdown()
            server.server_close()

    def test_speedtest_candidate_dials_temp_tunnel_cleans_up_and_caches(self) -> None:
        fake_node = {
            "id": "jp-cand-99",
            "probe_status": "available",
            "config_text": "client\ndev tun\n",
        }
        fake_proc = mock.MagicMock()
        with (
            mock.patch.object(vm, "read_nodes", return_value=[fake_node]),
            mock.patch.object(vm, "_speedtest_mem_available_bytes", return_value=180 * 1024 * 1024),
            mock.patch.object(vm, "get_free_test_index", return_value=77),
            mock.patch.object(vm, "release_test_index") as release_idx,
            mock.patch.object(vm, "run_openvpn_until_ready", return_value=(True, "ok", fake_proc)),
            mock.patch.object(vm, "setup_policy_routing", return_value=True),
            mock.patch.object(vm, "cleanup_policy_routing") as cleanup_route,
            mock.patch.object(vm, "stop_process") as stop_proc,
            mock.patch.object(
                vm,
                "_run_interface_curl_speedtest",
                return_value={"ok": True, "ttfb_ms": 530, "download_bps": 1_650_000, "bytes": 1_500_000},
            ) as curl_mock,
        ):
            res = vm.speedtest_candidate("jp-cand-99")
            self.assertTrue(res["ok"])
            self.assertTrue(res["speedtest_ok"])
            self.assertFalse(res["cached"])
            self.assertEqual(res["ttfb_ms"], 530)
            self.assertEqual(res["diagnosis"], "healthy")
            cleanup_route.assert_called_once()
            stop_proc.assert_called_once_with(fake_proc)
            release_idx.assert_called_once_with(77)

            # Immediate repeat hits 60s cache without redialing
            res2 = vm.speedtest_candidate("jp-cand-99")
            self.assertTrue(res2["ok"])
            self.assertTrue(res2["cached"])
            self.assertEqual(curl_mock.call_count, 1)

            # Snapshot fields include cached candidate speedtest
            fields = vm._speedtest_fields_for("candidate:jp-cand-99", "jp-cand-99", "", max_age=1800.0)
            self.assertEqual(fields["ttfb_ms"], 530)
            self.assertEqual(fields["download_bps"], 1_650_000)

        # Memory guard (< 112 MiB) rejects candidate speedtest
        with vm._speedtest_cache_lock:
            vm._speedtest_cache.clear()
        with (
            mock.patch.object(vm, "read_nodes", return_value=[fake_node]),
            mock.patch.object(vm, "_speedtest_mem_available_bytes", return_value=100 * 1024 * 1024),
        ):
            low = vm.speedtest_candidate("jp-cand-99")
            self.assertFalse(low["ok"])
            self.assertEqual(low["error_code"], "low_memory")


if __name__ == "__main__":
    unittest.main()
