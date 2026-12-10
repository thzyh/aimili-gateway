"""节点收藏、优先探测排序、512 MiB 护栏热备占位与手动提前切换/互换测试。"""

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
import control_api
import favorites
import node_pool
import proxy_server
import recovery_policy
import vpngate_manager as manager
from egress_repair import RepairStore


class FakeProcess:
    def __init__(self, alive: bool = True, pid: int = 1234):
        self.alive = alive
        self.pid = pid

    def poll(self):
        return None if self.alive else 1


class FavoritesAndStandbyPromoteTests(unittest.TestCase):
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
        manager.standby_favorite_replace_cooldown.clear()
        manager.last_favorite_standby_upgrade_at = 0.0
        with manager.standby_manual_pins_lock:
            manager.standby_manual_pins.clear()
        with manager.recovery_workers_lock:
            manager.recovery_workers.clear()
            manager.standby_health_workers.clear()

    def tearDown(self):
        manager.dedicated_standbys.clear()
        manager.dedicated_standby_resources.clear()
        manager.exit_slots.clear()
        manager.standby_favorite_replace_cooldown.clear()
        manager.last_favorite_standby_upgrade_at = 0.0
        with manager.standby_manual_pins_lock:
            manager.standby_manual_pins.clear()

    def test_favorite_store_multilevel_matching_note_limit_and_persistence(self):
        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / "favorites.json"
            store = favorites.FavoriteStore(path)
            saved = store.upsert(
                node_id="JP_198.51.100.10_443_tcp",
                ip="198.51.100.10",
                exit_ip="203.0.113.10",
                country_short="jp",
                country="Japan",
                proxy_type="residential",
                owner="AS2516 KDDI",
                note="晚高峰\x00很稳",
            )
            self.assertEqual(saved["country_short"], "JP")
            self.assertEqual(saved["note"], "晚高峰 很稳")

            # 1) 精确 node_id 匹配
            self.assertIsNotNone(store.match_node({"id": "JP_198.51.100.10_443_tcp"}))
            # 2) 同主机换端口重启上线，通过 ip 兜底匹配
            self.assertEqual(
                store.match_node({"id": "JP_198.51.100.10_1194_udp", "ip": "198.51.100.10"})["id"],
                saved["id"],
            )
            # 3) 仅真实出口 IP 相同也能匹配
            self.assertEqual(
                store.match_node({"id": "JP_other", "exit_ip": "203.0.113.10"})["id"],
                saved["id"],
            )

            # 更新备注与持久化重载
            updated = store.update_note(saved["id"], "极度纯净家宽")
            self.assertEqual(updated["note"], "极度纯净家宽")
            reloaded = favorites.FavoriteStore(path)
            self.assertEqual(reloaded.get(saved["id"])["note"], "极度纯净家宽")

            # 上限保护（100 条）
            for idx in range(1, favorites.MAX_FAVORITES):
                reloaded.upsert(node_id=f"JP_198.51.101.{idx}_443_tcp", ip=f"198.51.101.{idx}")
            with self.assertRaises(OverflowError):
                reloaded.upsert(node_id="JP_overflow", ip="198.51.102.1")

            self.assertTrue(reloaded.delete(saved["id"]))
            self.assertIsNone(reloaded.get(saved["id"]))

    def test_candidate_queue_and_rank_candidates_prioritize_favorites_without_breaking_policy(self):
        with tempfile.TemporaryDirectory() as root:
            store = favorites.FavoriteStore(Path(root) / "favorites.json")
            store.upsert(node_id="jp-fav-res", ip="198.51.100.20")
            store.upsert(node_id="us-fav-dc", ip="198.51.100.99")

            # 1) 探测队列：收藏节点必须排在上一轮有效节点和普通新节点之前
            queue = node_pool.candidate_queue(
                [
                    {"id": "jp-normal-new", "ip": "198.51.100.1"},
                    {"id": "jp-prev-ok", "ip": "198.51.100.2"},
                    {"id": "jp-fav-res-reborn", "ip": "198.51.100.20"},
                ],
                retained=[],
                blacklist={},
                tested_ids=set(),
                now=1000.0,
                preferred_ids={"jp-prev-ok"},
                favorite_matcher=store.is_favorite,
            )
            self.assertEqual([n["id"] for n in queue], ["jp-fav-res-reborn", "jp-prev-ok", "jp-normal-new"])

            # 2) 选路排序：同国同类型收藏优先；但跨国机房收藏绝不能超过本国住宅
            nodes = [
                {"id": "jp-fast-res", "country_short": "JP", "ip_type": "residential", "probe_status": "available", "config_text": "c", "latency_ms": 60, "probed_at": 1000},
                {"id": "jp-fav-res", "country_short": "JP", "ip_type": "residential", "probe_status": "available", "config_text": "c", "latency_ms": 140, "probed_at": 1000},
                {"id": "us-fav-dc", "country_short": "US", "ip_type": "hosting", "probe_status": "available", "config_text": "c", "latency_ms": 40, "probed_at": 1000},
            ]
            ranked = recovery_policy.rank_candidates(nodes, "JP", recovery_policy.DEFAULTS, 1010.0, favorite_matcher=store.is_favorite)
            self.assertEqual([n["id"] for n in ranked], ["jp-fav-res", "jp-fast-res", "us-fav-dc"])

    def test_recovery_policy_validate_is_backward_compatible_with_auto_promote_flag(self):
        legacy = {k: v for k, v in recovery_policy.DEFAULTS.items() if k != "autoPromoteFavoriteStandby"}
        validated = recovery_policy.validate(legacy)
        self.assertTrue(validated["autoPromoteFavoriteStandby"])
        explicit_off = dict(recovery_policy.DEFAULTS, autoPromoteFavoriteStandby=False)
        self.assertFalse(recovery_policy.validate(explicit_off)["autoPromoteFavoriteStandby"])

    def test_manual_promote_slot_with_swap_moves_healthy_active_to_standby_with_zero_dial(self):
        old_proc = FakeProcess(alive=True, pid=1111)
        sb_proc = FakeProcess(alive=True, pid=2222)
        manager.exit_slots[0] = {
            "slot": 0, "device": "tun120", "table": 200, "port": manager.slot_port(0),
            "node_id": "jp-active-old", "country": "Japan", "country_short": "JP",
            "ip": "198.51.100.1", "ip_type": "residential", "desired_country": "JP",
            "desired_proxy_type": "residential", "process": old_proc, "status": "up",
            "egress_ok": True, "exit_ip": "198.51.100.1", "config_path": "/tmp/old.ovpn",
        }
        manager.dedicated_standbys[1] = {
            "index": 1, "device": "tun136", "table": 216, "port": manager.standby_port(1),
            "node_id": "jp-standby-fav", "country": "Japan", "country_short": "JP",
            "candidate_ip": "198.51.100.2", "proxy_type": "residential",
            "process": sb_proc, "status": "ready", "egress_ok": True, "exit_ip": "198.51.100.2",
        }
        with tempfile.TemporaryDirectory() as root, ExitStack() as stack:
            stack.enter_context(mock.patch.object(manager, "egress_repair_store", RepairStore(Path(root) / "r.json")))
            stack.enter_context(mock.patch.object(manager, "standby_target_indices", return_value=[0, 1]))
            stack.enter_context(mock.patch.object(manager, "dedicated_standby_config_snapshot", return_value=[{"index": 1, "target": "slot:0", "countries": []}]))
            stack.enter_context(mock.patch.object(manager, "ensure_policy_routing", return_value=True))
            stack.enter_context(mock.patch.object(manager, "check_interface_exit_ip", return_value=(True, "198.51.100.2")))
            stack.enter_context(mock.patch.object(manager, "detach_promoted_standby_config", return_value="/tmp/sb.ovpn"))
            ensure_slot = stack.enter_context(mock.patch.object(manager, "ensure_slot_proxy"))
            ensure_sb = stack.enter_context(mock.patch.object(manager, "ensure_dedicated_standby_proxy"))
            stack.enter_context(mock.patch.object(manager, "check_slot_egress", return_value=(True, "198.51.100.2")))
            stack.enter_context(mock.patch.object(manager, "set_slot_pin"))
            stack.enter_context(mock.patch.object(manager, "write_slots_state"))
            stack.enter_context(mock.patch.object(manager, "write_dedicated_standby_state"))
            stack.enter_context(mock.patch.object(manager, "log_to_json"))
            bring_up = stack.enter_context(mock.patch.object(manager, "bring_up_dedicated_standby"))

            result = manager.manual_promote_dedicated_standby(1, swap=True)

        self.assertTrue(result["ok"])
        self.assertTrue(result["swapped"])
        self.assertEqual(result["node_id"], "jp-standby-fav")
        self.assertEqual(manager.exit_slots[0]["node_id"], "jp-standby-fav")
        self.assertEqual(manager.exit_slots[0]["device"], "tun136")
        # 原健康节点零拨号直接转入专属热备
        self.assertEqual(manager.dedicated_standbys[1]["node_id"], "jp-active-old")
        self.assertEqual(manager.dedicated_standbys[1]["device"], "tun120")
        self.assertTrue(manager.dedicated_standbys[1]["egress_ok"])
        ensure_slot.assert_called_once_with(0, "tun136")
        ensure_sb.assert_called_once_with(1)
        bring_up.assert_not_called()

    def test_manual_promote_preserves_healthy_slot_when_precheck_or_socks_fails(self):
        old_proc = FakeProcess(alive=True, pid=1111)
        sb_proc = FakeProcess(alive=True, pid=2222)
        active_snapshot = {
            "slot": 0, "device": "tun120", "table": 200, "port": manager.slot_port(0),
            "node_id": "jp-active-healthy", "country": "Japan", "country_short": "JP",
            "ip": "198.51.100.1", "ip_type": "residential", "process": old_proc,
            "status": "up", "egress_ok": True, "exit_ip": "198.51.100.1",
        }
        standby_snapshot = {
            "index": 1, "device": "tun136", "table": 216, "port": manager.standby_port(1),
            "node_id": "jp-standby-broken", "country": "Japan", "country_short": "JP",
            "candidate_ip": "198.51.100.2", "proxy_type": "residential",
            "process": sb_proc, "status": "ready", "egress_ok": True, "exit_ip": "198.51.100.2",
        }

        # Case 1: 切换前复检失败 -> 绝不触碰原健康出口
        manager.exit_slots[0] = dict(active_snapshot)
        manager.dedicated_standbys[1] = dict(standby_snapshot)
        with tempfile.TemporaryDirectory() as root, ExitStack() as stack:
            stack.enter_context(mock.patch.object(manager, "egress_repair_store", RepairStore(Path(root) / "r.json")))
            stack.enter_context(mock.patch.object(manager, "standby_target_indices", return_value=[0, 1]))
            stack.enter_context(mock.patch.object(manager, "dedicated_standby_config_snapshot", return_value=[{"index": 1, "target": "slot:0", "countries": []}]))
            stack.enter_context(mock.patch.object(manager, "ensure_policy_routing", return_value=True))
            stack.enter_context(mock.patch.object(manager, "check_interface_exit_ip", return_value=(False, "")))
            stack.enter_context(mock.patch.object(manager, "write_dedicated_standby_state"))
            stack.enter_context(mock.patch.object(manager.threading, "Thread"))
            ensure_slot = stack.enter_context(mock.patch.object(manager, "ensure_slot_proxy"))

            res1 = manager.manual_promote_dedicated_standby(1, swap=True)

        self.assertFalse(res1["ok"])
        self.assertEqual(res1["error_code"], "standby_unhealthy")
        self.assertTrue(res1["preserved_previous"])
        self.assertEqual(manager.exit_slots[0]["node_id"], "jp-active-healthy")
        ensure_slot.assert_not_called()

        # Case 2: 正式 SOCKS 实测失败 -> 原子切回原健康出口与设备
        manager.exit_slots[0] = dict(active_snapshot)
        manager.dedicated_standbys[1] = dict(standby_snapshot)
        with tempfile.TemporaryDirectory() as root, ExitStack() as stack:
            stack.enter_context(mock.patch.object(manager, "egress_repair_store", RepairStore(Path(root) / "r.json")))
            stack.enter_context(mock.patch.object(manager, "standby_target_indices", return_value=[0, 1]))
            stack.enter_context(mock.patch.object(manager, "dedicated_standby_config_snapshot", return_value=[{"index": 1, "target": "slot:0", "countries": []}]))
            stack.enter_context(mock.patch.object(manager, "ensure_policy_routing", return_value=True))
            stack.enter_context(mock.patch.object(manager, "check_interface_exit_ip", return_value=(True, "198.51.100.2")))
            stack.enter_context(mock.patch.object(manager, "detach_promoted_standby_config", return_value="/tmp/sb.ovpn"))
            ensure_slot = stack.enter_context(mock.patch.object(manager, "ensure_slot_proxy"))
            stack.enter_context(mock.patch.object(manager, "check_slot_egress", return_value=(False, "")))
            stack.enter_context(mock.patch.object(manager.time, "sleep"))
            cleanup = stack.enter_context(mock.patch.object(manager, "_cleanup_staged_tunnel"))
            stack.enter_context(mock.patch.object(manager, "write_slots_state"))
            stack.enter_context(mock.patch.object(manager, "write_dedicated_standby_state"))
            stack.enter_context(mock.patch.object(manager.threading, "Thread"))

            res2 = manager.manual_promote_dedicated_standby(1, swap=False)

        self.assertFalse(res2["ok"])
        self.assertEqual(res2["error_code"], "standby_promote_failed")
        self.assertTrue(res2["preserved_previous"])
        self.assertEqual(manager.exit_slots[0]["node_id"], "jp-active-healthy")
        self.assertEqual(ensure_slot.call_args_list[-1].args, (0, "tun120"))
        cleanup.assert_called_once()

    def test_favorite_standby_auto_upgrade_respects_512m_guardrails_pins_policy_and_cooldown(self):
        configs = [{"index": 1, "target": "slot:0", "countries": []}]
        manager.dedicated_standbys[1] = {
            "index": 1, "device": "tun136", "table": 216, "node_id": "jp-plain-standby",
            "country_short": "JP", "proxy_type": "residential", "process": FakeProcess(alive=True),
            "egress_ok": True, "exit_ip": "198.51.100.5",
        }
        fav_res = {
            "id": "jp-fav-res", "country_short": "JP", "ip": "198.51.100.88",
            "ip_type": "residential", "probe_status": "available", "config_text": "client",
            "latency_ms": 110, "probed_at": 5000.0,
        }
        fav_dc = {
            "id": "jp-fav-dc", "country_short": "JP", "ip": "198.51.100.89",
            "ip_type": "hosting", "probe_status": "available", "config_text": "client",
            "latency_ms": 90, "probed_at": 5000.0,
        }
        low_mem = capacity.HostFacts(512 * 1024 * 1024, 80 * 1024 * 1024, 1, 0.3)
        high_load = capacity.HostFacts(512 * 1024 * 1024, 180 * 1024 * 1024, 1, 2.5)
        healthy_host = capacity.HostFacts(512 * 1024 * 1024, 180 * 1024 * 1024, 1, 0.4)

        with tempfile.TemporaryDirectory() as root:
            fstore = favorites.FavoriteStore(Path(root) / "favorites.json")
            fstore.upsert(node_id="jp-fav-res", ip="198.51.100.88")
            fstore.upsert(node_id="jp-fav-dc", ip="198.51.100.89")
            rstore = RepairStore(Path(root) / "r.json")

            with ExitStack() as stack:
                stack.enter_context(mock.patch.object(manager, "favorite_store", fstore))
                stack.enter_context(mock.patch.object(manager, "egress_repair_store", rstore))
                stack.enter_context(mock.patch.object(manager, "_standby_enabled", return_value=True))
                stack.enter_context(mock.patch.object(manager, "_standby_target_profile", return_value={"country": "JP", "proxy_type": "residential"}))
                stack.enter_context(mock.patch.object(manager, "main_mutation_allowed", return_value=True))
                stack.enter_context(mock.patch.object(manager, "reserved_slot_candidate_ids", return_value=set()))
                stack.enter_context(mock.patch.object(manager, "main_reserved_candidate_ids", return_value=set()))
                stack.enter_context(mock.patch.object(manager, "dedicated_standby_candidate_ids", return_value={"jp-plain-standby"}))
                stack.enter_context(mock.patch.object(manager, "read_nodes", return_value=[fav_res]))

                # 1) 内存不足（<112 MiB）必须跳过，保护 512 MiB VPS
                with mock.patch.object(manager.capacity, "read_host_facts", return_value=low_mem):
                    self.assertFalse(manager._maybe_schedule_favorite_standby_upgrade(configs, recovery_policy.DEFAULTS, 5000.0))

                # 2) CPU 负载过高必须跳过
                with mock.patch.object(manager.capacity, "read_host_facts", return_value=high_load):
                    self.assertFalse(manager._maybe_schedule_favorite_standby_upgrade(configs, recovery_policy.DEFAULTS, 5000.0))

                # 3) 开关关闭时跳过
                with mock.patch.object(manager.capacity, "read_host_facts", return_value=healthy_host):
                    self.assertFalse(manager._maybe_schedule_favorite_standby_upgrade(
                        configs, dict(recovery_policy.DEFAULTS, autoPromoteFavoriteStandby=False), 5000.0
                    ))

                # 4) 人工锁定的热备必须跳过
                with manager.standby_manual_pins_lock:
                    manager.standby_manual_pins.add(1)
                with mock.patch.object(manager.capacity, "read_host_facts", return_value=healthy_host):
                    self.assertFalse(manager._maybe_schedule_favorite_standby_upgrade(configs, recovery_policy.DEFAULTS, 5000.0))
                with manager.standby_manual_pins_lock:
                    manager.standby_manual_pins.clear()

                # 5) 严格同策略：只有机房收藏时绝不降级覆盖住宅热备
                with mock.patch.object(manager.capacity, "read_host_facts", return_value=healthy_host), \
                     mock.patch.object(manager, "read_nodes", return_value=[fav_dc]):
                    self.assertFalse(manager._maybe_schedule_favorite_standby_upgrade(configs, recovery_policy.DEFAULTS, 5000.0))

                # 6) 全部护栏通过时：成功调度 1 次，且进入 30 分钟冷却防抖
                done = threading.Event()
                upgraded = []

                def fake_bring_up(idx, cand):
                    upgraded.append((idx, cand["id"]))
                    done.set()
                    return True

                with mock.patch.object(manager.capacity, "read_host_facts", return_value=healthy_host), \
                     mock.patch.object(manager, "bring_up_dedicated_standby", side_effect=fake_bring_up), \
                     mock.patch.object(manager, "write_dedicated_standby_state"), \
                     mock.patch.object(manager, "log_to_json"):
                    self.assertTrue(manager._maybe_schedule_favorite_standby_upgrade(configs, recovery_policy.DEFAULTS, 5000.0))
                    self.assertTrue(done.wait(timeout=2.0))
                    # 等待 worker 清理 recovery_workers
                    time.sleep(0.05)
                    # 30 分钟冷却期内不得再次触发
                    self.assertFalse(manager._maybe_schedule_favorite_standby_upgrade(configs, recovery_policy.DEFAULTS, 5200.0))

                self.assertEqual(upgraded, [(1, "jp-fav-res")])

    def test_list_and_save_favorites_work_with_live_slots_without_name_error(self):
        with tempfile.TemporaryDirectory() as root:
            fstore = favorites.FavoriteStore(Path(root) / "favorites.json")
            slot_proc = FakeProcess(alive=True)
            slot_proc.pid = 41002
            manager.exit_slots[2] = {
                "slot": 2,
                "device": "tun139",
                "node_id": "JP_121.2.126.49_1517_tcp",
                "ip": "121.2.126.49",
                "exit_ip": "121.2.126.49",
                "country": "日本",
                "country_short": "JP",
                "ip_type": "residential",
                "owner": "NTT Communications",
                "process": slot_proc,
            }
            nodes = [
                {
                    "id": "JP_121.2.126.49_1517_tcp",
                    "ip": "121.2.126.49",
                    "exit_ip": "121.2.126.49",
                    "country_short": "JP",
                    "country": "日本",
                    "ip_type": "residential",
                    "owner": "NTT Communications",
                    "probe_status": "available",
                    "latency_ms": 120,
                }
            ]
            with mock.patch.object(manager, "favorite_store", fstore), \
                 mock.patch.object(manager, "read_nodes", return_value=nodes), \
                 mock.patch.object(manager, "safe_main_status", return_value={"active": True, "candidate_id": "JP_main", "exit_ip": "133.32.152.219"}):
                # 模拟从固定出口卡片收藏（前端不传 agw-* 的 node_id）
                saved = manager.save_favorite({
                    "ip": "121.2.126.49",
                    "exit_ip": "121.2.126.49",
                    "country_short": "JP",
                    "proxy_type": "residential",
                })
                self.assertTrue(saved["ok"])
                self.assertEqual(saved["item"]["node_id"], "JP_121.2.126.49_1517_tcp")
                self.assertEqual(saved["item"]["owner"], "NTT Communications")

                listed = manager.list_favorites()
                self.assertEqual(len(listed["items"]), 1)
                self.assertTrue(listed["items"][0]["online"])
                self.assertEqual(listed["items"][0]["in_use_by"], "slot:2")
                self.assertGreater(listed["items"][0]["quality_score"], 0)
                self.assertEqual(listed["items"][0]["proto"], "tcp")

    def test_kill_unregistered_slot_processes_protects_swapped_standby_tunnel(self):
        """互换后原槽位 OpenVPN 进程带有 AIMILI_SLOT=2 但登记在 dedicated_standbys[3]，绝不可被误杀。"""
        with tempfile.TemporaryDirectory() as root:
            proc_root = Path(root) / "proc"
            net_root = Path(root) / "net"
            (net_root / "tun122").mkdir(parents=True)
            (net_root / "tun139").mkdir(parents=True)

            # 模拟两个进程：42001 是刚互换到热备位的原槽位进程（带槽位标记），42099 是真孤儿进程
            marker_bytes = manager.SLOT_PROCESS_MARKER.encode("utf-8")
            (proc_root / "42001").mkdir(parents=True)
            (proc_root / "42001" / "cmdline").write_bytes(
                b"\x00".join([b"openvpn", b"--dev", b"tun122", b"--setenv", marker_bytes, b"2"]) + b"\x00"
            )
            (proc_root / "42099").mkdir(parents=True)
            (proc_root / "42099" / "cmdline").write_bytes(
                b"\x00".join([b"openvpn", b"--dev", b"tun199", b"--setenv", marker_bytes, b"2"]) + b"\x00"
            )

            swapped_standby_proc = FakeProcess(alive=True)
            swapped_standby_proc.pid = 42001
            active_slot_proc = FakeProcess(alive=True)
            active_slot_proc.pid = 42002

            manager.exit_slots[2] = {"slot": 2, "device": "tun139", "process": active_slot_proc}
            manager.dedicated_standbys[3] = {"index": 3, "device": "tun122", "process": swapped_standby_proc}

            killed: list[int] = []
            with mock.patch.object(manager.sys, "platform", "linux"), \
                 mock.patch.object(manager.os, "kill", side_effect=lambda pid, sig: killed.append(pid)), \
                 mock.patch.object(manager.time, "sleep"):
                manager.kill_unregistered_slot_openvpn_processes(2, proc_root=proc_root, net_root=net_root)

            # 只允许清理真孤儿 42099，绝不允许误杀互换后在热备位运行的 42001
            self.assertNotIn(42001, killed)
            self.assertIn(42099, killed)

    def test_quality_score_consistent_between_runtime_standby_and_favorites(self):
        """同一节点在运行出口、专属热备、主连接与收藏管理中的优选评分必须完全一致。"""
        with tempfile.TemporaryDirectory() as root:
            fstore = favorites.FavoriteStore(Path(root) / "favorites.json")
            now = 1_800_000_000.0
            stale_probe = now - 3600.0  # 1 小时前的旧候选探测时间
            fresh_check = now - 15.0    # 15 秒前的实时健康巡检时间

            slot_node = {
                "id": "JP_217.178.24.158_58154_udp",
                "ip": "217.178.24.158",
                "exit_ip": "217.178.24.158",
                "country_short": "JP",
                "country": "日本",
                "ip_type": "residential",
                "quality": "normal",
                "probe_status": "available",
                "egress_latency_ms": 608,
                "speed": 150_000_000,
                "sessions": 8,
                "probed_at": stale_probe,
            }
            standby_node = {
                "id": "JP_60.121.52.130_1945_tcp",
                "ip": "60.121.52.130",
                "exit_ip": "60.121.52.130",
                "country_short": "JP",
                "country": "日本",
                "ip_type": "datacenter",
                "quality": "proxy",
                "probe_status": "available",
                "egress_latency_ms": 1148,
                "speed": 120_000_000,
                "sessions": 30,
                "probed_at": stale_probe,
            }
            main_node = {
                "id": "JP_183.180.185.73_1024_udp",
                "ip": "183.180.185.73",
                "exit_ip": "1.21.53.180",
                "country_short": "JP",
                "country": "日本",
                "ip_type": "residential",
                "quality": "normal",
                "probe_status": "available",
                "egress_latency_ms": 500,
                "speed": 140_000_000,
                "sessions": 25,
                "probed_at": stale_probe,
            }

            fstore.upsert(node_id=slot_node["id"], ip=slot_node["ip"], exit_ip=slot_node["exit_ip"], country_short="JP", country="日本", proxy_type="residential")
            fstore.upsert(node_id=standby_node["id"], ip=standby_node["ip"], exit_ip=standby_node["exit_ip"], country_short="JP", country="日本", proxy_type="datacenter")
            fstore.upsert(node_id=main_node["id"], ip=main_node["ip"], exit_ip=main_node["exit_ip"], country_short="JP", country="日本", proxy_type="residential")

            manager.exit_slots[1] = {
                "slot": 1,
                "node_id": slot_node["id"],
                "ip": slot_node["ip"],
                "exit_ip": slot_node["exit_ip"],
                "country_short": "JP",
                "country": "日本",
                "ip_type": "residential",
                "status": "up",
                "egress_ok": True,
                "egress_checked_at": fresh_check,
                "latency_ms": 12,
                "process": FakeProcess(alive=True),
            }
            manager.dedicated_standbys[2] = {
                "index": 2,
                "target": "slot:1",
                "node_id": standby_node["id"],
                "candidate_ip": standby_node["ip"],
                "exit_ip": standby_node["exit_ip"],
                "country_short": "JP",
                "proxy_type": "datacenter",
                "egress_ok": True,
                "checked_at": fresh_check,
                "process": FakeProcess(alive=True),
            }

            nodes = [slot_node, standby_node, main_node]
            main_state = {"proxy_ok": True, "proxy_ip": main_node["exit_ip"], "proxy_port": 7928, "last_check_at": fresh_check}
            with mock.patch.object(manager, "favorite_store", fstore), \
                 mock.patch.object(manager, "read_nodes", return_value=nodes), \
                 mock.patch.object(manager, "get_state", return_value=main_state), \
                 mock.patch.object(manager, "active_openvpn_running", return_value=True), \
                 mock.patch.object(manager, "active_openvpn_node_id", main_node["id"]), \
                 mock.patch.object(manager, "dedicated_standby_config_snapshot", return_value=[{"index": 2, "target": "slot:1", "countries": []}]), \
                 mock.patch.object(manager.time, "time", return_value=now):
                main_status = manager.safe_main_status()
                slot_snap = manager.managed_slot_snapshot(1)
                standby_snap = manager.dedicated_standby_snapshot()[0]
                fav_by_id = {item["node_id"]: item for item in manager.list_favorites()["items"]}

            self.assertIn("fresh:recent", main_status["quality_reasons"])
            self.assertEqual(fav_by_id[main_node["id"]]["quality_score"], main_status["quality_score"])
            self.assertEqual(fav_by_id[main_node["id"]]["quality_reasons"], main_status["quality_reasons"])
            self.assertEqual(fav_by_id[slot_node["id"]]["quality_score"], slot_snap["quality_score"])
            self.assertEqual(fav_by_id[slot_node["id"]]["quality_reasons"], slot_snap["quality_reasons"])
            self.assertEqual(fav_by_id[standby_node["id"]]["quality_score"], standby_snap["quality_score"])
            self.assertEqual(fav_by_id[standby_node["id"]]["quality_reasons"], standby_snap["quality_reasons"])

    def test_manual_promote_main_swap_and_rollback(self):
        """主连接提前切换（swap=True 互换 & 验证失败回滚）必须正常执行且不触发 NameError。"""
        old_main_proc = FakeProcess(alive=True)
        standby_proc = FakeProcess(alive=True)
        main_nodes = [
            {
                "id": "JP_183.180.185.73_1024_udp",
                "ip": "183.180.185.73",
                "exit_ip": "1.21.53.180",
                "country_short": "JP",
                "country": "日本",
                "ip_type": "residential",
                "probe_status": "available",
                "latency_ms": 500,
            },
            {
                "id": "JP_221.245.60.21_1194_tcp",
                "ip": "221.245.60.21",
                "exit_ip": "221.245.60.21",
                "country_short": "JP",
                "country": "日本",
                "ip_type": "residential",
                "probe_status": "available",
                "latency_ms": 620,
            },
        ]
        standby_rt = {
            "index": 0,
            "device": "tun135",
            "table": 61135,
            "node_id": "JP_221.245.60.21_1194_tcp",
            "country": "日本",
            "country_short": "JP",
            "proxy_type": "residential",
            "candidate_ip": "221.245.60.21",
            "exit_ip": "221.245.60.21",
            "process": standby_proc,
            "config_path": "",
            "egress_ok": True,
            "status": "ready",
        }
        manager.dedicated_standbys[0] = dict(standby_rt)

        state_store = {"proxy_ok": True, "proxy_ip": "1.21.53.180", "proxy_latency_ms": 480}
        saved_state = {}

        def fake_set_state(**kwargs):
            saved_state.update(kwargs)

        with tempfile.TemporaryDirectory() as root, ExitStack() as stack:
            stack.enter_context(mock.patch.object(manager, "egress_repair_store", RepairStore(Path(root) / "r.json")))
            stack.enter_context(mock.patch.object(manager, "standby_target_indices", return_value=[0]))
            stack.enter_context(mock.patch.object(manager, "dedicated_standby_config_snapshot", return_value=[{"index": 0, "target": "main", "countries": []}]))
            stack.enter_context(mock.patch.object(manager, "main_mutation_allowed", return_value=True))
            stack.enter_context(mock.patch.object(manager, "active_openvpn_process", old_main_proc))
            stack.enter_context(mock.patch.object(manager, "active_openvpn_node_id", "JP_183.180.185.73_1024_udp"))
            stack.enter_context(mock.patch.object(manager, "active_openvpn_identity", {"id": "JP_183.180.185.73_1024_udp", "country_short": "JP", "country": "日本", "ip_type": "residential"}))
            stack.enter_context(mock.patch.object(manager, "active_openvpn_device", "tun0"))
            stack.enter_context(mock.patch.object(manager, "active_openvpn_table", 100))
            stack.enter_context(mock.patch.object(manager, "active_openvpn_config_path", ""))
            stack.enter_context(mock.patch.object(manager, "get_state", return_value=state_store))
            stack.enter_context(mock.patch.object(manager, "set_state", side_effect=fake_set_state))
            stack.enter_context(mock.patch.object(manager, "read_nodes", return_value=[dict(n) for n in main_nodes]))
            stack.enter_context(mock.patch.object(manager, "write_json"))
            stack.enter_context(mock.patch.object(manager, "ensure_policy_routing", return_value=True))
            stack.enter_context(mock.patch.object(manager, "check_interface_exit_ip", return_value=(True, "221.245.60.21")))
            stack.enter_context(mock.patch.object(manager, "detach_promoted_standby_config", return_value=""))
            stack.enter_context(mock.patch.object(manager, "reset_main_proxy_connections"))
            stack.enter_context(mock.patch.object(manager, "check_proxy_health", return_value={"ok": True, "ip": "221.245.60.21", "latency_ms": 610}))
            ensure_sb = stack.enter_context(mock.patch.object(manager, "ensure_dedicated_standby_proxy"))
            stack.enter_context(mock.patch.object(manager, "write_dedicated_standby_state"))
            stack.enter_context(mock.patch.object(manager, "log_to_json"))

            res = manager.manual_promote_dedicated_standby(0, swap=True)
            self.assertTrue(res["ok"], res)
            self.assertTrue(res["swapped"])
            self.assertEqual(res["target"], "main")
            self.assertEqual(res["node_id"], "JP_221.245.60.21_1194_tcp")
            self.assertEqual(manager.active_openvpn_node_id, "JP_221.245.60.21_1194_tcp")
            self.assertEqual(manager.active_openvpn_device, "tun135")
            # 原主连接已零拨号转入热备位 0，且保留正确入口 IP 与出口 IP
            swapped = manager.dedicated_standbys[0]
            self.assertEqual(swapped["node_id"], "JP_183.180.185.73_1024_udp")
            self.assertEqual(swapped["device"], "tun0")
            self.assertEqual(swapped["candidate_ip"], "183.180.185.73")
            self.assertEqual(swapped["exit_ip"], "1.21.53.180")
            self.assertTrue(swapped["egress_ok"])
            self.assertGreater(saved_state.get("last_check_at", 0), 0)
            ensure_sb.assert_called_once_with(0)

        # 验证失败场景：正式主代理复测失败时原子回滚到原健康主连接
        manager.dedicated_standbys[0] = dict(standby_rt)
        with tempfile.TemporaryDirectory() as root, ExitStack() as stack:
            stack.enter_context(mock.patch.object(manager, "egress_repair_store", RepairStore(Path(root) / "r.json")))
            stack.enter_context(mock.patch.object(manager, "standby_target_indices", return_value=[0]))
            stack.enter_context(mock.patch.object(manager, "dedicated_standby_config_snapshot", return_value=[{"index": 0, "target": "main", "countries": []}]))
            stack.enter_context(mock.patch.object(manager, "main_mutation_allowed", return_value=True))
            stack.enter_context(mock.patch.object(manager, "active_openvpn_process", old_main_proc))
            stack.enter_context(mock.patch.object(manager, "active_openvpn_node_id", "JP_183.180.185.73_1024_udp"))
            stack.enter_context(mock.patch.object(manager, "active_openvpn_identity", {"id": "JP_183.180.185.73_1024_udp", "country_short": "JP", "country": "日本", "ip_type": "residential"}))
            stack.enter_context(mock.patch.object(manager, "active_openvpn_device", "tun0"))
            stack.enter_context(mock.patch.object(manager, "active_openvpn_table", 100))
            stack.enter_context(mock.patch.object(manager, "active_openvpn_config_path", ""))
            stack.enter_context(mock.patch.object(manager, "get_state", return_value=state_store))
            stack.enter_context(mock.patch.object(manager, "ensure_policy_routing", return_value=True))
            stack.enter_context(mock.patch.object(manager, "check_interface_exit_ip", return_value=(True, "221.245.60.21")))
            stack.enter_context(mock.patch.object(manager, "detach_promoted_standby_config", return_value=""))
            stack.enter_context(mock.patch.object(manager, "reset_main_proxy_connections"))
            stack.enter_context(mock.patch.object(manager, "check_proxy_health", return_value={"ok": False, "error": "timeout"}))
            cleanup = stack.enter_context(mock.patch.object(manager, "_cleanup_staged_tunnel"))
            stack.enter_context(mock.patch.object(manager, "write_dedicated_standby_state"))
            stack.enter_context(mock.patch.object(manager.threading, "Thread"))

            res_fail = manager.manual_promote_dedicated_standby(0, swap=True)
            self.assertFalse(res_fail["ok"])
            self.assertEqual(res_fail["error_code"], "standby_promote_failed")
            self.assertTrue(res_fail["preserved_previous"])
            self.assertEqual(manager.active_openvpn_node_id, "JP_183.180.185.73_1024_udp")
            self.assertEqual(manager.active_openvpn_device, "tun0")
            cleanup.assert_called_once()


if __name__ == "__main__":
    unittest.main()
