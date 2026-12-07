"""稳定性、先建后拆（MBB）、热备晋升、评分冷却与故障注入测试。"""

from __future__ import annotations

import json
import tempfile
import threading
import time
import unittest
from contextlib import ExitStack
from pathlib import Path
from unittest import mock

import capacity
import proxy_server
import recovery_policy
import vpn_utils
import vpngate_manager as manager
from egress_repair import RepairStore
from main_assignment import MainAssignmentCoordinator


class FakeProcess:
    def __init__(self, alive: bool = True, pid: int = 1234):
        self.alive = alive
        self.pid = pid

    def poll(self):
        return None if self.alive else 1


class StabilityAndMBBTests(unittest.TestCase):
    def setUp(self):
        manager.dedicated_standbys.clear()
        manager.dedicated_standby_resources.clear()
        manager.dedicated_standby_proxy_stops.clear()
        manager.dedicated_standby_proxy_registries.clear()
        manager.dedicated_standby_fail_counts.clear()
        manager.exit_slots.clear()
        manager.exit_slot_proxy_stops.clear()
        manager.exit_slot_proxy_registries.clear()
        manager.exit_slot_proxy_devices.clear()
        manager.pending_candidate_ids.clear()
        manager.slot_bad_nodes.clear()
        manager.standby_last_health_check.clear()
        with manager.recovery_workers_lock:
            manager.recovery_workers.clear()
            manager.standby_health_workers.clear()

    def tearDown(self):
        manager.dedicated_standbys.clear()
        manager.dedicated_standby_resources.clear()
        manager.exit_slots.clear()
        manager.exit_slot_proxy_stops.clear()
        manager.exit_slot_proxy_registries.clear()
        manager.exit_slot_proxy_devices.clear()
        manager.pending_candidate_ids.clear()
        manager.slot_bad_nodes.clear()

    def test_zero_latency_never_outranks_verified_positive_latency(self):
        nodes = [
            {
                "id": "jp-zero",
                "country_short": "JP",
                "ip_type": "residential",
                "probe_status": "available",
                "config_text": "client",
                "latency_ms": 0,
                "egress_latency_ms": 0,
                "probed_at": 1000,
            },
            {
                "id": "jp-real",
                "country_short": "JP",
                "ip_type": "residential",
                "probe_status": "available",
                "config_text": "client",
                "latency_ms": 180,
                "egress_latency_ms": 180,
                "probed_at": 1000,
            },
        ]
        ranked = recovery_policy.rank_candidates(nodes, "JP", recovery_policy.DEFAULTS, now=1010)
        self.assertEqual([n["id"] for n in ranked], ["jp-real", "jp-zero"])
        self.assertEqual(recovery_policy.node_latency_ms(nodes[0]), 999999.0)
        self.assertEqual(recovery_policy.node_latency_ms(nodes[1]), 180.0)

    def test_quality_score_prefers_stable_node_over_flaky_low_latency_node(self):
        flaky = {
            "id": "jp-flaky",
            "country_short": "JP",
            "ip_type": "residential",
            "probe_status": "available",
            "config_text": "client",
            "latency_ms": 50,
            "success_count": 1,
            "failure_count": 6,
            "drop_count": 3,
            "probed_at": 1000,
        }
        stable = {
            "id": "jp-stable",
            "country_short": "JP",
            "ip_type": "residential",
            "probe_status": "available",
            "config_text": "client",
            "latency_ms": 160,
            "success_count": 12,
            "failure_count": 0,
            "drop_count": 0,
            "uptime_seconds": 7200,
            "probed_at": 1000,
        }
        s_flaky = recovery_policy.node_quality_score(flaky, now=1010)["score"]
        s_stable = recovery_policy.node_quality_score(stable, now=1010)["score"]
        self.assertGreater(s_stable, s_flaky)
        ranked = recovery_policy.rank_candidates([flaky, stable], "JP", recovery_policy.DEFAULTS, now=1010)
        self.assertEqual(ranked[0]["id"], "jp-stable")

    def test_shared_graduated_cooldown_survives_healthy_and_isolates_resource_pressure(self):
        with tempfile.TemporaryDirectory() as root:
            clock = [1000.0]
            path = Path(root) / "repair.json"
            store = RepairStore(path, now=lambda: clock[0])

            # 宿主机资源压力与探测目标抖动绝不能污染候选节点全局冷却
            self.assertEqual(store.cool_candidate("standby:0", "jp-ok", 600, scope="resource_pressure"), 0.0)
            self.assertEqual(store.cool_candidate("standby:0", "jp-ok", 600, scope="probe_target"), 0.0)
            self.assertFalse(store.is_candidate_cooled("jp-ok"))

            # 节点自身故障进入跨槽位共享分级冷却：600 -> 3600 -> 21600
            u1 = store.cool_candidate("standby:0", "jp-bad", 600, scope="node_global", reason="dial_failed")
            self.assertEqual(u1, 1600.0)
            # 另一槽位/健康切换或清理不得抹掉共享冷却
            store.mark_healthy("standby:0", "jp-good")
            store.clear("standby:0")
            reloaded = RepairStore(path, now=lambda: clock[0])
            self.assertTrue(reloaded.is_candidate_cooled("jp-bad", "standby:2"))

            clock[0] = 1700.0
            u2 = reloaded.cool_candidate("slot:1", "jp-bad", 600, scope="node_global", reason="egress_failed")
            self.assertEqual(u2, 1700.0 + 3600.0)

            reloaded.record_candidate_success("jp-bad")
            self.assertFalse(reloaded.is_candidate_cooled("jp-bad"))

    def test_budget_exhausted_reevaluation_respects_manual_lock(self):
        with tempfile.TemporaryDirectory() as root:
            clock = [1000.0]
            store = RepairStore(Path(root) / "repair.json", now=lambda: clock[0])
            store.require_manual("standby:0", "recovery_budget_exhausted")
            store.require_manual("standby:1", "recovery_budget_exhausted", manual_locked=True)
            store.require_manual("standby:2", "replacement_failed")

            # 冷却期内不复评
            self.assertFalse(store.reevaluate_budget_exhausted("standby:0", cooldown_seconds=1800))
            clock[0] = 2900.0
            self.assertTrue(store.reevaluate_budget_exhausted("standby:0", cooldown_seconds=1800))
            self.assertEqual(store.get("standby:0")["status"], "retry_wait")
            # 人工锁定或非预算耗尽原因绝不自动解锁
            self.assertFalse(store.reevaluate_budget_exhausted("standby:1", cooldown_seconds=1800))
            self.assertFalse(store.reevaluate_budget_exhausted("standby:2", cooldown_seconds=1800))

    def test_ensure_slot_proxy_switches_device_dynamically_without_closing_listener(self):
        stop_ev = threading.Event()
        registry = proxy_server.ConnRegistry()
        manager.exit_slot_proxy_stops[1] = stop_ev
        manager.exit_slot_proxy_registries[1] = registry
        manager.exit_slot_proxy_devices[1] = "tun11"

        with mock.patch.object(manager.time, "sleep") as sleep_mock:
            manager.ensure_slot_proxy(1, "tun121")

        self.assertFalse(stop_ev.is_set())
        self.assertEqual(manager.exit_slot_proxy_devices[1], "tun121")
        self.assertEqual(registry.current_generation, 1)
        self.assertEqual(manager._slot_proxy_bound_device(1), "tun121")
        sleep_mock.assert_not_called()

    def test_promote_standby_verifies_real_socks_preserves_desired_policy_and_rejects_broken_promotion(self):
        slot, index = 0, 1
        standby_rt = {
            "device": "tun121",
            "table": 201,
            "process": FakeProcess(),
            "node_id": "us-dc-standby",
            "country": "United States",
            "country_short": "US",
            "candidate_ip": "198.51.100.77",
            "proxy_type": "datacenter",
            "exit_ip": "198.51.100.77",
            "egress_ok": True,
        }
        active_rt = {
            "device": "tun10",
            "table": 110,
            "process": FakeProcess(alive=False),
            "node_id": "jp-res-dead",
            "country_short": "JP",
            "ip_type": "residential",
        }
        manager.exit_slots[slot] = dict(active_rt)
        manager.dedicated_standbys[index] = dict(standby_rt)

        with ExitStack() as stack:
            stack.enter_context(mock.patch.object(manager, "_healthy_dedicated_standby_index", return_value=index))
            stack.enter_context(mock.patch.object(manager, "per_slot_country", return_value="JP"))
            stack.enter_context(mock.patch.object(manager, "per_slot_type", return_value="residential"))
            stack.enter_context(mock.patch.object(manager, "ensure_slot_proxy"))
            stack.enter_context(mock.patch.object(manager, "check_slot_egress", return_value=(True, "198.51.100.77")))
            stack.enter_context(mock.patch.object(manager, "stop_process"))
            stack.enter_context(mock.patch.object(manager, "cleanup_policy_routing"))
            stack.enter_context(mock.patch.object(manager, "detach_promoted_standby_config", return_value="cfg"))
            stack.enter_context(mock.patch.object(manager, "set_slot_pin"))
            set_country = stack.enter_context(mock.patch.object(manager, "set_slot_country"))
            set_type = stack.enter_context(mock.patch.object(manager, "set_slot_type"))
            stack.enter_context(mock.patch.object(manager, "egress_repair_store"))
            stack.enter_context(mock.patch.object(manager, "write_slots_state"))
            stack.enter_context(mock.patch.object(manager, "write_dedicated_standby_state"))
            stack.enter_context(mock.patch.object(manager.threading, "Thread"))
            stack.enter_context(mock.patch.object(manager, "log_to_json"))

            ok = manager.promote_dedicated_standby_to_slot(slot)

        self.assertTrue(ok)
        promoted = manager.exit_slots[slot]
        self.assertTrue(promoted["egress_ok"])
        self.assertGreater(promoted["latency_ms"], 0)
        self.assertEqual(promoted["desired_country"], "JP")
        self.assertEqual(promoted["desired_proxy_type"], "residential")
        self.assertTrue(promoted["fallback_active"])
        self.assertIn("cross_country_fallback", promoted["fallback_reason"])
        self.assertIn("datacenter_fallback", promoted["fallback_reason"])
        set_country.assert_not_called()
        set_type.assert_not_called()

        # 晋升后 SOCKS 实测失败必须拒绝标记健康并回收隧道
        manager.exit_slots[slot] = dict(active_rt)
        manager.dedicated_standbys[index] = dict(standby_rt)
        repair_mock = mock.MagicMock()
        with ExitStack() as stack:
            stack.enter_context(mock.patch.object(manager, "_healthy_dedicated_standby_index", return_value=index))
            stack.enter_context(mock.patch.object(manager, "ensure_slot_proxy"))
            stack.enter_context(mock.patch.object(manager, "check_slot_egress", return_value=(False, "")))
            stack.enter_context(mock.patch.object(manager.time, "sleep"))
            stack.enter_context(mock.patch.object(manager, "stop_process"))
            stack.enter_context(mock.patch.object(manager, "cleanup_policy_routing"))
            stack.enter_context(mock.patch.object(manager, "detach_promoted_standby_config", return_value="cfg"))
            stack.enter_context(mock.patch.object(manager, "egress_repair_store", repair_mock))
            stack.enter_context(mock.patch.object(manager, "write_slots_state"))
            stack.enter_context(mock.patch.object(manager, "write_dedicated_standby_state"))
            stack.enter_context(mock.patch.object(manager, "log_to_json"))

            ok_broken = manager.promote_dedicated_standby_to_slot(slot)

        self.assertFalse(ok_broken)
        repair_mock.mark_healthy.assert_not_called()

    def test_standby_make_before_break_preserves_healthy_standby_on_candidate_failure(self):
        old_proc = FakeProcess(alive=True, pid=501)
        old_runtime = {
            "index": 0,
            "device": "tun120",
            "table": 200,
            "port": manager.standby_port(0),
            "node_id": "jp-old-healthy",
            "country": "Japan",
            "country_short": "JP",
            "proxy_type": "residential",
            "candidate_ip": "198.51.100.1",
            "process": old_proc,
            "config_path": "",
            "status": "ready",
            "egress_ok": True,
            "exit_ip": "198.51.100.1",
        }
        manager.dedicated_standbys[0] = dict(old_runtime)
        new_node = {
            "id": "jp-new-bad",
            "country": "Japan",
            "country_short": "JP",
            "ip_type": "residential",
            "ip": "198.51.100.2",
            "config_text": "client",
        }
        with tempfile.TemporaryDirectory() as root, ExitStack() as stack:
            stack.enter_context(mock.patch.object(manager, "CONFIG_DIR", Path(root)))
            stack.enter_context(mock.patch.object(manager, "egress_repair_store", RepairStore(Path(root) / "repair.json")))
            stack.enter_context(mock.patch.object(manager, "run_openvpn_until_ready", return_value=(False, "auth_failed", None)))
            stack.enter_context(mock.patch.object(manager, "mark_candidate_unavailable"))
            tear_down = stack.enter_context(mock.patch.object(manager, "tear_down_dedicated_standby"))

            ok = manager._bring_up_reserved_dedicated_standby(0, new_node, "jp-new-bad")

        self.assertFalse(ok)
        tear_down.assert_not_called()
        self.assertEqual(manager.dedicated_standbys[0]["node_id"], "jp-old-healthy")
        self.assertTrue(manager.dedicated_standbys[0]["egress_ok"])

    def test_slot_mbb_defers_under_low_memory_and_preserves_healthy_exit(self):
        old_slot = {
            "slot": 0,
            "device": "tun10",
            "table": 110,
            "port": manager.slot_port(0),
            "node_id": "jp-old",
            "status": "up",
            "process": FakeProcess(alive=True),
            "egress_ok": True,
        }
        manager.exit_slots[0] = dict(old_slot)
        new_node = {"id": "jp-new", "country": "Japan", "country_short": "JP", "ip": "198.51.100.9", "ip_type": "residential", "config_text": "client"}
        with (
            mock.patch.object(manager.capacity, "read_host_facts", return_value=capacity.HostFacts(512 * 1048576, 40 * 1048576, 1, 0.2)),
            mock.patch.object(manager, "recovery_event"),
        ):
            res = manager._replace_healthy_slot_make_before_break(0, new_node, "jp-new", old_slot)

        self.assertFalse(res["ok"])
        self.assertEqual(res["error_code"], "resource_pressure")
        self.assertTrue(res["preserved_previous"])
        self.assertEqual(manager.exit_slots[0]["node_id"], "jp-old")

    def test_check_managed_slot_self_heals_socks_without_killing_healthy_tunnel(self):
        manager.exit_slots[0] = {
            "slot": 0,
            "device": "tun10",
            "table": 110,
            "port": manager.slot_port(0),
            "node_id": "jp-live",
            "country": "Japan",
            "country_short": "JP",
            "ip": "198.51.100.5",
            "ip_type": "residential",
            "process": FakeProcess(alive=True),
            "status": "up",
            "egress_ok": True,
            "exit_ip": "198.51.100.5",
        }
        with ExitStack() as stack:
            stack.enter_context(mock.patch.object(manager, "get_slot_country_map", return_value={"0": "JP"}))
            stack.enter_context(mock.patch.object(manager, "get_slot_type_map", return_value={"0": "residential"}))
            stack.enter_context(mock.patch.object(manager, "read_nodes", return_value=[]))
            stack.enter_context(mock.patch.object(manager, "slot_process_alive", return_value=True))
            stack.enter_context(mock.patch.object(manager, "ensure_policy_routing", return_value=True))
            stack.enter_context(mock.patch.object(manager, "check_slot_egress", side_effect=[(False, ""), (True, "198.51.100.5")]))
            stack.enter_context(mock.patch.object(manager, "check_interface_exit_ip", return_value=(True, "198.51.100.5")))
            ensure_proxy = stack.enter_context(mock.patch.object(manager, "ensure_slot_proxy"))
            repair_once = stack.enter_context(mock.patch.object(manager, "repair_slot_once"))
            stack.enter_context(mock.patch.object(manager, "write_slots_state"))
            stack.enter_context(mock.patch.object(manager, "egress_repair_store"))
            stack.enter_context(mock.patch.object(manager, "recovery_event"))

            snap = manager.check_managed_slot(0)

        self.assertTrue(snap["ok"])
        self.assertTrue(snap["egress_ok"])
        ensure_proxy.assert_called_once_with(0, "tun10", force_restart=True)
        repair_once.assert_not_called()

    def test_openvpn_command_adds_persist_tun_and_keepalive_for_long_lived_tunnels(self):
        with tempfile.TemporaryDirectory() as root:
            cfg = Path(root) / "node.ovpn"
            cfg.write_text("client\nproto udp\nremote 198.51.100.1 1194\n", encoding="utf-8")
            cmd_long = manager.openvpn_command(str(cfg), route_nopull=True, dev="tun10", keep_alive=True)
            cmd_probe = manager.openvpn_command(str(cfg), route_nopull=True, dev="tun99", keep_alive=False)
        self.assertIn("--persist-tun", cmd_long)
        self.assertIn("--keepalive", cmd_long)
        self.assertNotIn("--persist-tun", cmd_probe)

    def test_enrich_ip_info_prefers_real_exit_ip_over_entry_ip(self):
        fake_cache = {
            "198.51.100.99": {
                "owner": "Real Exit ISP",
                "asn": "AS64500",
                "as_name": "REALEXIT",
                "location": "Japan Tokyo",
                "ip_type": "residential",
                "quality": "normal",
                "cached_at": time.time(),
            }
        }
        nodes = [{"ip": "203.0.113.10", "exit_ip": "198.51.100.99"}]
        with mock.patch.object(vpn_utils, "load_ip_cache", return_value=fake_cache):
            vpn_utils.enrich_ip_info(nodes)
        self.assertEqual(nodes[0]["owner"], "Real Exit ISP")
        self.assertEqual(nodes[0]["ip_info_source"], "exit_ip")
        self.assertEqual(nodes[0]["ip_info_confidence"], "high")

    def test_main_assignment_prunes_terminal_operations_history(self):
        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / "main_assignment.json"
            coord = MainAssignmentCoordinator(path)
            for idx in range(60):
                coord._save_operation(
                    {
                        "idempotency_hash": f"h-{idx}",
                        "operation_id": f"op-{idx}",
                        "state": "committed",
                        "created_at": float(idx),
                    },
                    active=False,
                )
            data = json.loads(path.read_text(encoding="utf-8"))
            self.assertLessEqual(len(data["operations"]), 50)

    def test_standby_health_check_not_blocked_by_busy_dial_worker(self):
        manager.dedicated_standbys[1] = {
            "index": 1,
            "device": "tun121",
            "table": 201,
            "process": FakeProcess(alive=True),
            "egress_ok": True,
            "node_id": "jp-healthy-standby",
        }
        # 模拟 standby 0 正在慢拨号，已占满 maxConcurrentDials=1
        with manager.recovery_workers_lock:
            manager.recovery_workers.add(0)

        started_targets = []
        done = threading.Event()

        def fake_maintain(cfg):
            started_targets.append(cfg["index"])
            done.set()

        with tempfile.TemporaryDirectory() as root, ExitStack() as stack:
            stack.enter_context(mock.patch.object(manager, "egress_repair_store", RepairStore(Path(root) / "r.json")))
            stack.enter_context(mock.patch.object(manager, "dedicated_standby_config_snapshot", return_value=[
                {"index": 0, "target": "main", "countries": []},
                {"index": 1, "target": "slot:0", "countries": []},
            ]))
            stack.enter_context(mock.patch.object(manager, "_maintain_standby", side_effect=fake_maintain))
            manager.maintain_dedicated_standbys_once()
            self.assertTrue(done.wait(timeout=2.0))

        self.assertEqual(started_targets, [1])

    def test_assign_node_to_slot_is_idempotent_when_same_healthy_node_already_running(self):
        proc = FakeProcess(alive=True, pid=4321)
        manager.exit_slots[1] = {
            "slot": 1,
            "device": "tun138",
            "table": 218,
            "port": manager.slot_port(1),
            "node_id": "jp-running",
            "country": "Japan",
            "country_short": "JP",
            "ip": "115.179.206.241",
            "process": proc,
            "status": "up",
            "egress_ok": True,
            "exit_ip": "115.179.206.241",
        }
        node = {
            "id": "jp-running",
            "country": "Japan",
            "country_short": "JP",
            "ip": "115.179.206.241",
            "probe_status": "available",
            "config_text": "client",
        }
        with ExitStack() as stack:
            stack.enter_context(mock.patch.object(manager, "get_exit_slot_config", return_value={"active": [0, 1]}))
            stack.enter_context(mock.patch.object(manager, "read_nodes", return_value=[node]))
            stack.enter_context(mock.patch.object(manager, "main_reserved_candidate_ids", return_value=set()))
            stack.enter_context(mock.patch.object(manager, "reserved_slot_candidate_ids", return_value=set()))
            stack.enter_context(mock.patch.object(manager, "load_ui_config", return_value={}))
            stack.enter_context(mock.patch.object(manager, "get_paused_slots", return_value=set()))
            stack.enter_context(mock.patch.object(manager, "_save_slot_lists"))
            stack.enter_context(mock.patch.object(manager, "set_slot_pin"))
            stack.enter_context(mock.patch.object(manager, "egress_repair_store"))
            stack.enter_context(mock.patch.object(manager, "write_slots_state"))
            tear_down = stack.enter_context(mock.patch.object(manager, "tear_down_slot"))
            bring_up = stack.enter_context(mock.patch.object(manager, "bring_up_slot"))

            result = manager.assign_node_to_slot(1, "jp-running")

        self.assertTrue(result.get("ok"))
        self.assertEqual(result.get("ip"), "115.179.206.241")
        tear_down.assert_not_called()
        bring_up.assert_not_called()

    def test_bring_up_reserved_slot_avoids_tun_occupied_by_live_standby(self):
        # 模拟历史热备晋升后，standby 2 正在占用槽位 1 默认的 tun121 / table 201
        occupied_dev = manager.slot_device(1)
        occupied_table = manager.slot_table(1)
        manager.dedicated_standbys[2] = {
            "index": 2,
            "device": occupied_dev,
            "table": occupied_table,
            "process": FakeProcess(alive=True, pid=9999),
            "egress_ok": True,
            "node_id": "jp-standby-live",
        }
        node = {
            "id": "jp-new-slot",
            "country": "Japan",
            "country_short": "JP",
            "ip": "198.51.100.88",
            "ip_type": "residential",
            "config_text": "client",
            "latency_ms": 120,
        }
        used_devs = []
        used_tables = []

        def fake_ovpn(*_args, **kwargs):
            used_devs.append(kwargs.get("dev"))
            return True, "ok", FakeProcess(alive=True, pid=5555)

        def fake_route(dev, table):
            used_tables.append(table)
            return True

        with tempfile.TemporaryDirectory() as root, ExitStack() as stack:
            stack.enter_context(mock.patch.object(manager, "CONFIG_DIR", Path(root)))
            stack.enter_context(mock.patch.object(manager, "slot_config_path", return_value=Path(root) / "slot_1.ovpn"))
            stack.enter_context(mock.patch.object(manager, "kill_unregistered_slot_openvpn_processes"))
            stack.enter_context(mock.patch.object(manager, "run_openvpn_until_ready", side_effect=fake_ovpn))
            stack.enter_context(mock.patch.object(manager, "setup_policy_routing", side_effect=fake_route))
            ensure_proxy = stack.enter_context(mock.patch.object(manager, "ensure_slot_proxy"))
            stack.enter_context(mock.patch.object(manager, "log_to_json"))

            ok = manager._bring_up_reserved_slot(1, node, "jp-new-slot")

        self.assertTrue(ok)
        self.assertEqual(len(used_devs), 1)
        self.assertNotEqual(used_devs[0], occupied_dev)
        self.assertEqual(len(used_tables), 1)
        self.assertNotEqual(used_tables[0], occupied_table)
        ensure_proxy.assert_called_once_with(1, used_devs[0])
        self.assertEqual(manager.exit_slots[1]["device"], used_devs[0])
        self.assertEqual(manager.exit_slots[1]["table"], used_tables[0])

    def test_candidate_dial_failure_code_classifies_timeout_and_tls_blocked(self):
        self.assertEqual(
            manager._candidate_dial_failure_code("TCP: connect to [AF_INET]123.1.29.235:1880 failed: Connection timed out"),
            "candidate_dial_failed",
        )
        self.assertEqual(
            manager._candidate_dial_failure_code("[ERR_OVPN_TLS_BLOCKED] TLS 握手超时/失败"),
            "candidate_dial_failed",
        )


if __name__ == "__main__":
    unittest.main()
