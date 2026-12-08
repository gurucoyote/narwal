# Was narwal von kern lernen kann

Stand 08.12.2026. Quellen: `/root/3rd/kern` (Clone, v0.62.0), die Release-Notizen
0.56 bis 0.62 (`gh api repos/getkern/kern/releases`) und eigene Messungen, unten
mit Befehl.

Eigene Zahl zuerst, sonst ist jeder Vergleich wertlos:
`narwal run --rm alpine true` auf diesem WSL2-Host dreimal gemessen, 0,02 s als
root und 0,02 s als uid 1000 (Wandzeit, `/usr/bin/time`). kern nennt 2,3 ms für
den reinen Boxstart, docker/podman um 300 ms. narwal liegt dazwischen und
braucht dafür keinen Daemon.

## 1. Die Umgebung des Aufrufers gehört nicht in die Box (P1, erledigt)

kern 0.62.0 schreibt es in der Upgrade-Zeile: eine Box mit `--init` trug die
Umgebung, mit der kern gestartet wurde; Code in der Box konnte sie aus
`/proc/1/environ` lesen, und jedes `kern exec` hinein auch.

Bei narwal war es genauso, und nicht theoretisch. Gemessen am 08.12.2026 als
uid 1000 mit `GEHEIM=topsecret` in der Umgebung:

    narwal run --rm alpine sh -c 'tr "\0" "\n" < /proc/1/environ'

zeigte die komplette Umgebung des Aufrufers, darunter `CALDAV_PASSWORD=...` im
Klartext. Die Umgebung des Programms selbst war sauber (dort steht nur, was
Image und `-e` sagen); das Leck war PID 1, und PID 1 ist narwal.

Behoben: `initEnv()` in `internal/narwal/start.go` gibt den inneren Helfern
(`__init`, `__exec`, `__forward`) nur noch `PATH`, `HOME`, `NARWAL_ROOT`,
`XDG_CACHE_HOME` und `AKMESH_PASTA_DEBUG`. Nach der Änderung zeigt
`/proc/1/environ` nur diese Namen; zwei Tests in `env_test.go` halten das fest.

Was kern zusätzlich macht: in `crates/kern-isolation/src/sandbox.rs:333` leert
der CLI-Prozess seine Umgebung mit `env_clear()` und gibt nur eine kurze Liste
weiter, mit einem ausdrücklichen Opt-in (`inherit_env`) für den, der die
Umgebung wirklich will. Ein solches `--env-inherit` fehlt uns; niemand hat es
bisher gebraucht, und die Voreinstellung muss "nichts" bleiben.

## 2. exec als Nutzer der Box, nicht als root (P2, offen)

kern 0.56.0 hat die Voreinstellung gedreht: `kern exec <box>` läuft als der
Nutzer der Box (Image-`USER` oder `--user`), Root nur mit `-u root` - mit einer
eigenen "Changed behaviour"-Zeile für die Skripte, die das bricht. Docker macht
es genauso.

narwal macht es anders: exec landet als Box-Root, bei keep-id sogar mit einer
Warnung auf stderr ("runs as the box's root, not as uid 1212"). Für den Alltag
ist das der falsche Standard - ein `exec` soll dieselbe Identität haben wie das
Programm, sonst schreibt es Dateien, die dem Programm nicht gehören.

Der Weg dafür ist bekannt: nsenter kennt `-S UID` und `-G GID`. Bei einer
keep-id-Box ist es einen Schritt mehr, weil dort der Nutzer eine Namespace-Ebene
tiefer lebt; die innere Map gehört dem Aufrufer, also ist der Beitritt von außen
möglich, nur nicht über den Init-PID.

## 3. seccomp ist bei kern kein Zusatz, sondern die Voreinstellung (P2, offen)

`crates/kern-isolation/src/seccomp.rs` ist die lehrreichste Datei im Repo:

- Voreinstellung ist eine Allowlist (mobys Filter minus 35 Escape-Syscalls), die
  Denylist ist der Opt-out.
- Ein abgelehnter Aufruf antwortet mit `EPERM` und tötet nicht; nur echte
  Fluchtwege töten.
- Syscalls, die Software nur probiert (io_uring, perf, userfaultfd, keyring),
  antworten mit `ENOSYS`, damit der Fallback greift statt im Start zu sterben.
- `clone` wird nicht verboten, sondern seine Flags werden geprüft; `clone3`
  nicht, weil BPF dem Zeiger nicht folgen kann - deshalb fällt es unter
  `ENOSYS`.
- Für x86_64 wird der x32-Bit in der Syscall-Nummer getötet, sonst umgeht die
  fremde ABI die Nummernliste.
- Und der Punkt, den ich für den Umstieg am wichtigsten finde: ein AUDIT-Modus,
  der nur protokolliert, was eine Allowlist verweigern würde, damit man das Delta
  erst misst und dann umschaltet.

narwal hat nichts davon: gemessen ist `Seccomp` in einer Box identisch zum Host.
Eine Box mit `curl` im Netz, die `ptrace`, `bpf` oder Kernelmodule laden darf,
ist gegenüber dem Aufrufer nicht abgeschirmt, sie ist er. Für akmesh, wo Agenten
fremden Code in Boxen laufen lassen, ist das der größte offene Punkt.

## 4. Releases signieren, nicht nur Prüfsummen (P3, offen)

kern 0.56.0: jede Datei mit minisign signiert, das WSL-Rootfs byte-gleich zum
Release, `install.sh` verweigert eine ungesicherte Version, `install.ps1` sagt
dateiweise, was geprüft wurde.

narwal hat `SHA256SUMS` und sonst nichts. Eine Prüfsumme schützt gegen einen
kaputten Download, nicht gegen einen, der sie mitliefert. Der Aufwand ist klein:
Signatur der `SHA256SUMS` im Workflow, ein öffentlicher Schlüssel im README, und
der Prüfschritt in der Release-Doku.

## 5. Voreinstellungen ändern heißt: sie ankündigen (Muster, übernommen)

kern 0.61.0 beginnt mit "Read before upgrading - five defaults change, each has
a flag back", und 0.56.0 mit "Changed behaviour - two defaults change". Jede
Zeile nennt die neue Voreinstellung, was sie für Skripte bedeutet und den
Schalter zurück.

Das ist genau die Form, die unserer Release-Doku fehlte. Wir haben in v0.1.4
keep-id still zur Voreinstellung gemacht; im Tag-Text stand es, angekündigt war
es nicht. docs/design/release.md hat jetzt denselben Abschnitt: bei jeder
Verhaltensänderung "Read before upgrading" mit neuem Wert, Folge und Rückweg.

## 6. Kleinigkeiten mit Wert

- Startzeit auf WSL ohne systemd: kern hatte 2 s Wartezeit pro Box, weil es
  `systemd-run --user --scope` aufrief, und ersetzte das durch einen direkten
  D-Bus-Aufruf (`crates/kern-isolation/src/sdbus.rs`, Kommentar: 5,94 ms statt
  des Aufrufs). narwal ruft systemd nie auf; 0,02 s zeigen, dass der Weg ohne
  systemd der richtige war.
- `kern port-forward <box>`: einen Port nachträglich auf 127.0.0.1 öffnen, ohne
  Neustart. narwal braucht für `-p` den Start mit boxnet oder pasta; ein
  Nachtrag wäre ein eigenes kleines Feature.
- `exec --isolate` und `volume-subpath`: nette Ideen, aber ohne Notwendigkeit
  bei uns.
- WSL: kern notiert, dass Dateien auf `C:\` dem Distro-Nutzer gehören und
  `chown`/`chmod` behalten - das ist der `metadata`-Mount. narwals `/mnt/c`
  kommt von WSLs eigenem Mount; wer das braucht, ändert es dort, nicht in
  narwal.

## 7. Was wir nicht übernehmen

- Rust statt Go: der Grund für narwal ist die Nahtstelle zu akmesh und die
  Standardbibliothek, nicht Geschwindigkeit. 0,02 s belegen, dass das trägt.
- Eigene Sandbox-API und MCP-Server: kern positioniert sich als Sandbox für
  Agenten. Für uns ist der Agent akmesh; die Boxen sind die Bausteine, nicht das
  Produkt.
- Eine macOS-VM: ohne VM gibt es kein macOS, und ohne eigenen Kernel-Test wird
  daraus ein Versprechen ohne Deckung.

## 8. Die Docker-API ist kein Nein, sondern ein Noch-nicht

Meine erste Fassung dieses Dokuments hat kerns Docker-API-Kompatibilität
abgelehnt. Das war falsch, und Martin hat widersprochen: die Philosophie von
akmesh und damit von narwal ist, dem Agenten zu geben, was er erwartet - und
was er erwartet, ist docker. Unsere Befehle folgen schon dockers Schreibweise
(AGENTS.md, "Follow the tool the agent already knows"); die API ist dieselbe
Regel auf der anderen Seite der Naht.

Was die Engine-API ist: nicht unser CLI, sondern HTTP auf einem Socket,
`/_ping`, `POST /containers/create`, `/start`, `/exec`, `/logs`, `/images/json`.
Wer sie anbietet, lässt das docker-CLI, docker compose, Testcontainers und
VS Code unverändert ihre Boxen hier laufen lassen.

Der Preis ist nicht klein: kerns Kompatibilitätsschicht sind rund 22.700 Zeilen
Rust (`crates/kern-compat`, davon `api.rs` die Masse). Ein Teil davon ist
Buchhaltung, die wir schon haben (Boxen, Specs, Logs); neu sind der HTTP-Teil,
die Ereignisse und die Attrappen, an denen Klienten ihre Annahmen prüfen.

Ticket narwal-azi, mit der Frage nach dem Umfang zuerst - wer soll sich verbinden
dürfen (docker-CLI allein, compose, Testcontainers)?
