# Copyright 2026 Canonical
# See LICENSE file for licensing details.

"""Representation of the ubimi workload on a machine."""

import logging
import os
import shutil
import subprocess
from pathlib import Path

logger = logging.getLogger(__name__)

# Locations the charm writes the operator-supplied configurations to. ubimi and
# cdimage-sync are configured independently.
CONFIG_PATH = Path("/etc/ubimi/config.toml")
CDIMAGE_SYNC_CONFIG_PATH = Path("/etc/ubimi/cdimage-sync.toml")
UNIT_DIR = Path("/etc/systemd/system")
BIN_DIR = Path("/usr/bin")

UBIMI_UNIT = "ubimi.service"
CDIMAGE_SYNC_UNIT = "cdimage-sync.service"

# External commands the two binaries need at runtime, mapped to the Ubuntu
# package that provides them.
DEPENDENCIES = {
    "rsync": "rsync",
    "bsdtar": "libarchive-tools",
    "swift": "python3-swiftclient",
}

PROXY_VARIABLES = ("HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY")


class Indexer:
    """Manage the ubimi binaries, configuration and systemd units on a unit."""

    def __init__(
        self,
        *,
        config_path: Path = CONFIG_PATH,
        cdimage_sync_config_path: Path = CDIMAGE_SYNC_CONFIG_PATH,
        unit_dir: Path = UNIT_DIR,
        bin_dir: Path = BIN_DIR,
    ):
        self.config_path = Path(config_path)
        self.cdimage_sync_config_path = Path(cdimage_sync_config_path)
        self.unit_dir = Path(unit_dir)
        self.bin_dir = Path(bin_dir)

    def install_dependencies(self) -> None:
        """Install the external commands cdimage-sync shells out to."""
        missing = sorted(
            {package for command, package in DEPENDENCIES.items() if not shutil.which(command)}
        )
        if not missing:
            return
        logger.info("Installing runtime dependencies: %s", ", ".join(missing))
        self._run(["apt-get", "update"])
        self._run(["apt-get", "install", "--yes", *missing])

    def install_binaries(self, source_dir: Path) -> None:
        """Install the binaries built with the charm into /usr/bin."""
        source_dir = Path(source_dir)
        self.bin_dir.mkdir(parents=True, exist_ok=True)
        for name in ("ubimi", "cdimage-sync"):
            source = source_dir / name
            destination = self.bin_dir / name
            if source.exists():
                shutil.copyfile(source, destination)
                destination.chmod(0o755)
            elif not destination.exists():
                raise FileNotFoundError(f"missing bundled binary {name} in {source_dir}")

    def configure(
        self,
        config: str | None,
        cdimage_sync_config: str | None,
        *,
        ubimi_enabled: bool,
        cdimage_sync_enabled: bool,
    ) -> None:
        """Write the configurations and apply the systemd enablement state."""
        if config is not None:
            self.write_config(self.config_path, config)
        if cdimage_sync_config is not None:
            self.write_config(self.cdimage_sync_config_path, cdimage_sync_config)
        self.write_units()
        self._run(["systemctl", "daemon-reload"])
        self._apply(UBIMI_UNIT, enabled=ubimi_enabled)
        self._apply(CDIMAGE_SYNC_UNIT, enabled=cdimage_sync_enabled)

    def write_config(self, path: Path, content: str) -> None:
        """Dump the supplied configuration file verbatim to disk."""
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(content, encoding="utf-8")
        path.chmod(0o600)

    def write_units(self) -> None:
        """Install the systemd units for both provided binaries."""
        self.unit_dir.mkdir(parents=True, exist_ok=True)
        for name, content in (
            (UBIMI_UNIT, self.ubimi_unit()),
            (CDIMAGE_SYNC_UNIT, self.cdimage_sync_unit()),
        ):
            path = self.unit_dir / name
            path.write_text(content, encoding="utf-8")
            path.chmod(0o644)

    def ubimi_unit(self) -> str:
        """Return the ubimi systemd unit."""
        return self._unit(
            description="Ubuntu images indexer (ubimi)",
            service_type="simple",
            command=f"{self.bin_dir / 'ubimi'} -config {self.config_path}",
            restart=True,
        )

    def cdimage_sync_unit(self) -> str:
        """Return the cdimage-sync systemd unit."""
        return self._unit(
            description="Ubuntu images importer (cdimage-sync)",
            service_type="oneshot",
            command=f"{self.bin_dir / 'cdimage-sync'} -config {self.cdimage_sync_config_path}",
            restart=False,
        )

    def is_failed(self, unit: str) -> bool:
        """Return whether a unit is in the failed state."""
        result = subprocess.run(
            ["systemctl", "is-failed", "--quiet", unit],
            check=False,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        return result.returncode == 0

    def _unit(self, *, description: str, service_type: str, command: str, restart: bool) -> str:
        lines = [
            "[Unit]",
            f"Description={description}",
            "Documentation=https://github.com/ubuntu/ubimi",
            "Wants=network-online.target",
            "After=network-online.target",
            "",
            "[Service]",
            f"Type={service_type}",
            f"ExecStart={command}",
        ]
        if restart:
            lines += ["Restart=on-failure", "RestartSec=5s"]
        lines += self._environment()
        lines += ["", "[Install]", "WantedBy=multi-user.target", ""]
        return "\n".join(lines)

    def _environment(self) -> list[str]:
        """Return systemd Environment lines for any Juju-provided proxies."""
        lines = []
        for name in PROXY_VARIABLES:
            value = os.environ.get(f"JUJU_CHARM_{name}")
            if value:
                lines.append(f"Environment={name}={value}")
        return lines

    def _apply(self, unit: str, *, enabled: bool) -> None:
        if enabled:
            self._run(["systemctl", "enable", unit])
            # --no-block keeps a long-running cdimage-sync from stalling the hook.
            self._run(["systemctl", "restart", "--no-block", unit])
        else:
            self._run(["systemctl", "disable", "--now", unit], check=False)

    @staticmethod
    def _run(args: list[str], *, check: bool = True) -> subprocess.CompletedProcess:
        logger.debug("Running command: %s", " ".join(args))
        result = subprocess.run(args, check=check, text=True, capture_output=True)
        if result.stdout:
            logger.debug(result.stdout.strip())
        if result.stderr:
            logger.debug(result.stderr.strip())
        return result
