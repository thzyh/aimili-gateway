import unittest
import tempfile
from pathlib import Path
from unittest import mock

import capacity
import vpngate_manager as manager


class CapacityTests(unittest.TestCase):
    def test_small_host_keeps_current_four_slots_but_does_not_offer_unbounded_growth(self):
        facts = capacity.HostFacts(458 * 1024 * 1024, 191 * 1024 * 1024, 1, 0.2)
        limits = capacity.limits_for(facts, 4)
        self.assertEqual(limits.regular_exit_slots_max, 4)
        self.assertEqual(limits.target_valid_nodes_max, 200)
        self.assertEqual(limits.emergency_valid_nodes_max, 200)

    def test_pressure_reduces_future_limit_but_never_below_current_slots(self):
        facts = capacity.HostFacts(458 * 1024 * 1024, 20 * 1024 * 1024, 1, 2.0)
        limits = capacity.limits_for(facts, 4)
        self.assertEqual(limits.regular_exit_slots_max, 4)
        self.assertEqual(limits.target_valid_nodes_max, 16)
        self.assertEqual(limits.emergency_valid_nodes_max, 16)

    def test_effective_limits_recover_after_temporary_pressure(self):
        healthy = capacity.HostFacts(458 * 1024 * 1024, 191 * 1024 * 1024, 1, 0.2)
        pressure = capacity.HostFacts(458 * 1024 * 1024, 20 * 1024 * 1024, 1, 2.0)
        with tempfile.TemporaryDirectory() as folder:
            with mock.patch.object(manager, "CAPACITY_FILE", Path(folder) / "capacity.json"), \
                mock.patch.object(manager, "_active_regular_slot_count", return_value=4), \
                mock.patch.object(manager.capacity, "read_host_facts", side_effect=[healthy, pressure, healthy]), \
                mock.patch.object(manager, "_capacity_settings", {}), \
                mock.patch.object(manager, "TARGET_VALID_POOL_SIZE", 64), \
                mock.patch.object(manager, "TARGET_VALID_NODES", 64), \
                mock.patch.object(manager, "MAX_VALID_POOL_SIZE", 150):
                self.assertEqual(manager.refresh_capacity_limits().target_valid_nodes_max, 200)
                self.assertEqual(manager.TARGET_VALID_POOL_SIZE, 200)
                self.assertEqual(manager.refresh_capacity_limits().target_valid_nodes_max, 16)
                self.assertEqual(manager.TARGET_VALID_POOL_SIZE, 200)
                self.assertEqual(manager.refresh_capacity_limits().target_valid_nodes_max, 200)
                self.assertEqual(manager.TARGET_VALID_POOL_SIZE, 200)

    def test_over_limit_request_rejects_before_changing_slots(self):
        facts = capacity.HostFacts(2048 * 1024 * 1024, 1000 * 1024 * 1024, 2, 0.1)
        with mock.patch.object(manager, "refresh_capacity_limits", return_value=capacity.limits_for(facts, 4)), \
            mock.patch.object(manager, "_active_regular_slot_count", return_value=4), \
            mock.patch.object(manager, "set_exit_slot_config") as set_slots:
            result = manager.update_capacity(target=999, regular_slots=5)
        self.assertEqual(result["error_code"], "capacity_limit_exceeded")
        set_slots.assert_not_called()

    def test_expansion_requires_installed_protocol_and_firewall_ports(self):
        facts = capacity.HostFacts(2048 * 1024 * 1024, 1000 * 1024 * 1024, 2, 0.1)
        with mock.patch.object(manager, "refresh_capacity_limits", return_value=capacity.limits_for(facts, 4)), \
            mock.patch.object(manager, "_active_regular_slot_count", return_value=4), \
            mock.patch.object(manager, "_slot_expansion_ready", return_value=False), \
            mock.patch.object(manager, "set_exit_slot_config") as set_slots:
            result = manager.update_capacity(regular_slots=5)
        self.assertEqual(result["error_code"], "capacity_upgrade_required")
        set_slots.assert_not_called()

    def test_capacity_update_persists_targets_and_reports_pending_exit(self):
        facts = capacity.HostFacts(2048 * 1024 * 1024, 1000 * 1024 * 1024, 2, 0.1)
        with tempfile.TemporaryDirectory() as folder:
            capacity_file = Path(folder) / "capacity.json"
            with mock.patch.object(manager, "CAPACITY_FILE", capacity_file), \
                mock.patch.object(manager, "refresh_capacity_limits", return_value=capacity.limits_for(facts, 4)), \
                mock.patch.object(manager, "_active_regular_slot_count", return_value=4), \
                mock.patch.object(manager, "_slot_expansion_ready", return_value=True), \
                mock.patch.object(manager, "set_exit_slot_config", return_value={"count": 5}) as set_slots, \
                mock.patch.object(manager, "capacity_snapshot", return_value={"regularExitSlots": 5, "readyRegularExitSlots": 4}), \
                mock.patch.object(manager, "schedule_valid_pool_replenishment"), \
                mock.patch.object(manager.threading, "Thread"), \
                mock.patch.object(manager, "_capacity_settings", {}), \
                mock.patch.object(manager, "TARGET_VALID_POOL_SIZE", 64), \
                mock.patch.object(manager, "TARGET_VALID_NODES", 64), \
                mock.patch.object(manager, "MAX_VALID_POOL_SIZE", 150):
                result = manager.update_capacity(target=80, emergency=160, regular_slots=5)
                self.assertEqual(manager.TARGET_VALID_POOL_SIZE, 160)
            self.assertEqual(result["readyRegularExitSlots"], 4)
            self.assertEqual(set_slots.call_args.kwargs, {"count": 5})
            self.assertIn('"candidatePoolCapacity": 160', capacity_file.read_text(encoding="utf-8"))

    def test_capacity_file_failure_restores_previous_slot_count(self):
        facts = capacity.HostFacts(2048 * 1024 * 1024, 1000 * 1024 * 1024, 2, 0.1)
        with mock.patch.object(manager, "refresh_capacity_limits", return_value=capacity.limits_for(facts, 4)), \
            mock.patch.object(manager, "_active_regular_slot_count", return_value=4), \
            mock.patch.object(manager, "_slot_expansion_ready", return_value=True), \
            mock.patch.object(manager, "set_exit_slot_config", side_effect=[{"count": 5}, {"count": 4}]) as set_slots, \
            mock.patch.object(manager, "write_json", side_effect=OSError("disk full")):
            result = manager.update_capacity(regular_slots=5)
        self.assertEqual(result["error_code"], "capacity_storage_failed")
        self.assertEqual([call.kwargs["count"] for call in set_slots.call_args_list], [5, 4])

    def test_large_host_scales_in_steps(self):
        facts = capacity.HostFacts(4096 * 1024 * 1024, 3000 * 1024 * 1024, 4, 0.4)
        limits = capacity.limits_for(facts, 4)
        self.assertEqual(limits.regular_exit_slots_max, 16)
        self.assertEqual(limits.target_valid_nodes_max, 512)
        self.assertEqual(limits.emergency_valid_nodes_max, 512)

    def test_medium_host_has_two_hundred_cache_entries_without_increasing_exit_capacity(self):
        facts = capacity.HostFacts(469 * 1024 * 1024, 140 * 1024 * 1024, 1, 0.3)
        limits = capacity.limits_for(facts, 4)
        self.assertEqual(limits.regular_exit_slots_max, 4)
        self.assertEqual(limits.target_valid_nodes_max, 200)
        self.assertEqual(limits.emergency_valid_nodes_max, 200)

    def test_busy_host_stops_new_exits_and_recovers_without_reconfiguration(self):
        total = 4096 * 1024 * 1024
        calm = capacity.limits_for(capacity.HostFacts(total, 3000 * 1024 * 1024, 4, 0.4), 4)
        busy = capacity.limits_for(capacity.HostFacts(total, 3000 * 1024 * 1024, 4, 8.0), 4)
        self.assertEqual(calm.regular_exit_slots_max, 16)
        self.assertEqual(busy.regular_exit_slots_max, 4)
        self.assertEqual(busy.target_valid_nodes_max, 512)
        self.assertFalse(capacity.pool_probe_allowed(capacity.HostFacts(total, 100 * 1024 * 1024, 4, 8.0)))
        self.assertTrue(capacity.pool_probe_allowed(capacity.HostFacts(total, 100 * 1024 * 1024, 4, 0.4)))

    def test_process_semaphore_override_restricts_new_exits(self):
        facts = capacity.HostFacts(4096 * 1024 * 1024, 3000 * 1024 * 1024, 4, 0.4)
        limits = capacity.limits_for(facts, 4, process_limit=9)
        # 四条既有出口保留，但不再允许扩容：9 个进程不能容纳第五对。
        self.assertEqual(limits.regular_exit_slots_max, 4)

    def test_clamp_never_allows_emergency_below_target(self):
        facts = capacity.HostFacts(1024 * 1024 * 1024, 500 * 1024 * 1024, 2, 0.1)
        limits = capacity.limits_for(facts, 2)
        self.assertEqual(capacity.clamp_settings(999, 1, limits), (limits.target_valid_nodes_max, limits.target_valid_nodes_max))

    def test_disabling_main_connection_tears_down_main_and_standby_zero(self):
        facts = capacity.HostFacts(458 * 1024 * 1024, 210 * 1024 * 1024, 1, 0.2)
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            ui_cfg = {"connection_enabled": True, "exit_slot_active": [0, 1, 2]}
            def _load_cfg():
                return dict(ui_cfg)
            def _save_cfg(cfg):
                ui_cfg.clear()
                ui_cfg.update(cfg)
            with mock.patch.object(manager, "DATA_DIR", root), \
                mock.patch.object(manager, "CAPACITY_FILE", root / "capacity.json"), \
                mock.patch.object(manager, "NODES_FILE", root / "nodes.json"), \
                mock.patch.object(manager, "load_ui_config", side_effect=_load_cfg), \
                mock.patch.object(manager, "_write_ui_config_atomic", side_effect=_save_cfg), \
                mock.patch.object(manager, "refresh_capacity_limits", return_value=capacity.limits_for(facts, 3)), \
                mock.patch.object(manager, "_active_regular_slot_count", return_value=3), \
                mock.patch.object(manager, "get_exit_slot_config", return_value={"active": [0, 1, 2], "paused": []}), \
                mock.patch.object(manager, "get_active_slots", return_value=[0, 1, 2]), \
                mock.patch.object(manager, "get_paused_slots", return_value=set()), \
                mock.patch.object(manager, "stop_active_openvpn") as stop_main, \
                mock.patch.object(manager, "tear_down_dedicated_standby") as tear_standby, \
                mock.patch.object(manager, "write_dedicated_standby_state"), \
                mock.patch.object(manager, "set_state"), \
                mock.patch.object(manager, "read_nodes", return_value=[]), \
                mock.patch.object(manager, "_capacity_settings", {}), \
                mock.patch.object(manager, "TARGET_VALID_POOL_SIZE", 200), \
                mock.patch.object(manager, "TARGET_VALID_NODES", 200), \
                mock.patch.object(manager, "MAX_VALID_POOL_SIZE", 200):
                result = manager.update_capacity(emergency=72, regular_slots=3, main_enabled=False)
                self.assertFalse(result["mainEnabled"])
                self.assertEqual(result["logicalExits"], 3)
                self.assertEqual(result["candidatePoolCapacity"], 72)
                self.assertEqual(manager.standby_target_indices(), [1, 2, 3])
                self.assertEqual([row["index"] for row in manager.dedicated_standby_config_snapshot()], [1, 2, 3])
                self.assertTrue(manager.main_health_check_deferred())
                main_status = manager.safe_main_status()
                self.assertFalse(main_status["enabled"])
                self.assertFalse(main_status["active"])
                stop_main.assert_called_once()
                tear_standby.assert_called_once_with(0)


if __name__ == "__main__":
    unittest.main()
