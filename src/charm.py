#!/usr/bin/env python3
# Copyright 2026 Canonical
# See LICENSE file for licensing details.

"""Charmed Operator for the Ubuntu images index (ubimi)."""

import logging
from pathlib import Path
from subprocess import CalledProcessError, SubprocessError

import ops

from indexer import CDIMAGE_SYNC_UNIT, UBIMI_UNIT, Indexer

logger = logging.getLogger(__name__)

# The Go binaries are built into the charm by charmcraft.
CHARM_BIN_DIR = Path(__file__).parent.parent / "bin"


class UbuntuImagesIndexerCharm(ops.CharmBase):
    """Charmed Operator for ubimi."""

    def __init__(self, framework: ops.Framework):
        super().__init__(framework)
        self._indexer = Indexer()

        framework.observe(self.on.install, self._on_install)
        framework.observe(self.on.upgrade_charm, self._on_upgrade_charm)
        framework.observe(self.on.start, self._on_config_changed)
        framework.observe(self.on.config_changed, self._on_config_changed)
        framework.observe(self.on.update_status, self._on_update_status)

    def _on_install(self, _):
        """Install the workload binaries and their runtime dependencies."""
        self.unit.status = ops.MaintenanceStatus("installing ubimi")
        try:
            self._indexer.install_dependencies()
            self._indexer.install_binaries(CHARM_BIN_DIR)
        except (OSError, SubprocessError) as e:
            logger.error("failed to install ubimi: %s", e)
            self.unit.status = ops.BlockedStatus(
                "Failed to install the workload. Check `juju debug-log` for details."
            )

    def _on_upgrade_charm(self, _):
        """Refresh the installed workload after a charm upgrade."""
        self.unit.status = ops.MaintenanceStatus("upgrading ubimi")
        try:
            self._indexer.install_binaries(CHARM_BIN_DIR)
        except (OSError, SubprocessError) as e:
            logger.error("failed to upgrade ubimi: %s", e)
            self.unit.status = ops.BlockedStatus(
                "Failed to upgrade the workload. Check `juju debug-log` for details."
            )

    def _on_config_changed(self, _):
        """Dump the supplied configurations and apply the service enablement."""
        ubimi_enabled = bool(self.config.get("enable-ubimi", True))
        cdimage_sync_enabled = bool(self.config.get("enable-cdimage-sync", False))
        config = str(self.config.get("config") or "")
        cdimage_sync_config = str(self.config.get("cdimage-sync-config") or "")

        if ubimi_enabled and not config.strip():
            self.unit.status = ops.BlockedStatus("missing the ubimi configuration")
            return
        if cdimage_sync_enabled and not cdimage_sync_config.strip():
            self.unit.status = ops.BlockedStatus("missing the cdimage-sync configuration")
            return

        self.unit.status = ops.MaintenanceStatus("configuring ubimi")
        try:
            self._indexer.configure(
                config if config else None,
                cdimage_sync_config if cdimage_sync_config else None,
                ubimi_enabled=ubimi_enabled,
                cdimage_sync_enabled=cdimage_sync_enabled,
            )
        except (OSError, SubprocessError, CalledProcessError) as e:
            logger.error("failed to configure ubimi: %s", e)
            self.unit.status = ops.BlockedStatus(
                "Failed to configure the workload. Check `juju debug-log` for details."
            )
            return

        if ubimi_enabled or cdimage_sync_enabled:
            self.unit.status = ops.ActiveStatus()
        else:
            self.unit.status = ops.ActiveStatus("no services enabled")

    def _on_update_status(self, _):
        """Report a failed unit while a service is enabled."""
        enabled_units = []
        if self.config.get("enable-ubimi", True):
            enabled_units.append(UBIMI_UNIT)
        if self.config.get("enable-cdimage-sync", False):
            enabled_units.append(CDIMAGE_SYNC_UNIT)

        for unit in enabled_units:
            if self._indexer.is_failed(unit):
                self.unit.status = ops.BlockedStatus(f"{unit} has failed")
                return

        if not enabled_units:
            self.unit.status = ops.ActiveStatus("no services enabled")
        else:
            self.unit.status = ops.ActiveStatus()


if __name__ == "__main__":  # pragma: nocover
    ops.main(UbuntuImagesIndexerCharm)
