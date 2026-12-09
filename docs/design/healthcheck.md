# Healthchecks in narwal

Stand 09.12.2026. Entscheidung von Martin: der Healthcheck laeuft periodisch, damit das Feature die Erwartungen erfuellt, die ein Agent an Docker-Healthchecks stellt (Statusverlauf, `starting`, `unhealthy` nach Retries).

## Die Entscheidung

Die Schleife laeuft als Goroutine im Box-Init (`initBox`, `internal/narwal/run.go`), geschrieben nach `health.json` im Box-Verzeichnis ueber einen vor dem Pivot geoeffneten Verzeichnis-Fd (`openat` + `renameat`, `health_run.go`).

Begruendung: `initBox` ist bereits ein Go-Prozess, der als PID 1 lebt, Signale an das Programm weiterreicht und Kinder erntet. Eine Goroutine dort

- stirbt mit der Box und kann keine Waise werden (kein PDEATHSIG-Trick wie bei kern),
- laeuft schon in allen Namensraeumen, die eine Probe braucht (kein exec-Join, kein zweiter Ausstieg),
- braucht keinen Daemon und keinen Taktgeber von aussen.

## Was die anderen tun (gelesen 09.12.2026)

- Docker: der Daemon tickt, der Status steht im Container-State.
- Podman (libpod/healthcheck_linux.go, Build-Tag `systemd`): kein Daemon, also legt Podman je Container einen transienten systemd-Timer an, der alle `interval` einen frischen podman-Prozess `healthcheck run <id>` startet; `--on-unit-inactive` zaehlt ab dem Ende des letzten Laufs. Ohne systemd gibt es keine automatischen Checks (`healthcheck_unsupported.go`, DISABLE_HC_SYSTEMD als Notausgang, offener PR #27033 fuer Goroutinen). Das ist genau die Umgebung (WSL2 ohne user-Systemd, Alpine/OpenRC), in der narwal laufen soll - deshalb kein Vorbild.
- kern (Rust, daemonlos): forkt einen Checker-Prozess je Box, bindet ihn per PDEATHSIG an den Launcher, schreibt Health in ein Sidecar, folgt `--restart`, behaelt die Form der Probe (CMD gegen CMD-SHELL, damit Images ohne Shell funktionieren), kennt `health_action` none/restart/stop, benutzt das Image-`HEALTHCHECK`, wenn die Compose-Datei keins setzt.

Uebernommen aus Docker/kern ist die Semantik (Defaults 30s/30s/3/0s, `starting` bis zum ersten Erfolg oder Retries, Form der Probe, Ausgabe gekappt), nicht der Code. kern ist Apache-2.0, narwal BSD-3; es wurde nichts kopiert.

## Was gebaut ist (narwal-85b, narwal-6qg)

- Das Image-`HEALTHCHECK` wird gelesen (`image.json`), von `FROM` geerbt, in `narwal build` geparst (CMD, CMD-SHELL, NONE, `--interval`, `--timeout`, `--start-period`, `--start-interval`, `--retries`) und ueber `save`/`load` getragen. Unbekannte Option, fehlendes Kommando, Dauer <= 0: Fehler mit Zeilennummer.
- `narwal run`: `--health-cmd` (Wort oder JSON-Array), `--health-interval`, `--health-timeout`, `--health-retries`, `--health-start-period`, `--health-start-interval`, `--no-healthcheck`. Ein Timing-Flag ohne Check wird abgelehnt, nicht ignoriert.
- Die Schleife: erste Probe nach 100 ms, dann `interval`; innerhalb `start_period` gilt `start_interval`; Timeout killt die Prozessgruppe (Log-Exit 124); Ausgabe je Probe 256 Byte, letzte 5 Proben im Log; die Probe laeuft als Box-User im `WORKDIR` mit der Box-Umgebung.
- `stop` laesst den letzten Stand stehen (wie docker), `start` beginnt bei `starting`, `rm` raeumt die Datei mit dem Ordner weg.
- `ps` zeigt Docker's Zusatz (`Up 5 min (healthy)`, `(unhealthy)`, `(health: starting)`), `ps --format json` traegt `Health`, `inspect` und `/containers/{id}/json` tragen `State.Health`, und `/containers/json` denselben Status-Text - alle aus derselben health.json. Eine Box ohne Check bekommt kein Feld.
- compose gibt den healthcheck der Datei (oder des Images, wenn die Datei keins nennt) in den runSpec und liest danach nur noch die health.json: `depends_on: condition: service_healthy` wartet auf den echten Status, `compose ps` zeigt ihn live, eigene Proben gibt es nicht mehr. `disable: true` und `["NONE"]` schalten ab und ersetzen auch ein Image-HEALTHCHECK.

## Was noch fehlt

- `health_action` (kill/restart bei unhealthy) gibt es nicht, bewusst: wer das braucht, haengt es an ein eigenes Skript.

## Grenzen, die bleiben

- Kein Ticken ohne Box: der Checker ist Teil des Box-Init, also endet die Beobachtung mit der Box.
- Keine Probe ohne exec: eine Box, deren Namensraeume nicht mehr erreichbar sind, kann nichts mehr messen.
- `health_action` (kill/restart on unhealthy) gibt es nicht; wer das braucht, haengt es an `narwal ps` oder an ein eigenes Skript. Bewusst offen, kein stiller Teil des Features.
