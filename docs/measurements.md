# Messungen: narwal

Jede Zahl hier nennt den Befehl, der sie erzeugt hat, und die Umgebung,
in der er lief (WSL2 Alpine, als root, Kernel 6.18).

Die Abschnitte bis 06.12.2026 sind aus akmesh/docs/measurements.md
uebernommen, als der Befehl aus akmesh ausgezogen wurde; Pfade wie
internal/narwal stimmen in diesem Projekt genauso. Ab 06.12.2026 wird
hier weitergefuehrt.

Pfade wie /root/akmesh und Pfade unter $HOME sind Teil des Messprotokolls:
sie nennen den Rechner, auf dem gemessen wurde, nicht eine Vorgabe fuer
einen anderen. Der Rechnername in einer Messausgabe ist durch
<Rechnername> ersetzt; die Ausgabe war der Beweis, dass der Prozess im
Host lief, und das bleibt sie.

## narwal (02.12.2026)

- Groesse des Sammelbinarys mit narwal: 22.778.083 Bytes (21,7 MiB), genommen aus
  der `report:`-Zeile von `./scripts/build-bb.sh linux`.
- `pull docker.io/library/alpine:3.20` (eine Schicht), frisches NARWAL_ROOT:
  `real 0m3,429s`.
- Start einer Box aus einem liegenden Image, fuenf Laeufe:
  `/usr/bin/time -f %e ./akmesh narwal run --rm alpine:3.20 /bin/true`
  -> 0,08 / 0,04 / 0,04 / 0,05 / 0,05 s.
  Gegenprobe `podman run --rm alpine:3.20 /bin/true`: 0,84 / 0,86 / 0,78 s.
- Vor dem Umbau fragte `run` bei jedem Start das Manifest ab: 0,97 / 0,94 / 0,95 /
  1,00 / 0,94 s, also langsamer als podman und reine Wartezeit auf die Registry.
  Seit `imageFor()` wird ein vorhandenes Image ohne Anfrage benutzt; `narwal pull`
  ist der Befehl, der auffrischt.
- Batterie: `./scripts/test-akmesh.sh ./akmesh -g narwal` -> 8 Pruefungen, 0
  Fehler. Mit `NARWAL_TEST_NET=1` -> 11 Pruefungen, 0 Fehler (pull, run,
  hostname, ps, stop gegen Docker Hub).
- Voller Lauf: 528 Pruefungen, 0 Fehler, 25,3 s.
- `./scripts/help-audit.sh --check ./akmesh` -> exit 0.
## narwal: JSON, cp und die Docker-Vertraeglichkeit (02.12.2026)

- Sammelbinary mit allen neuen Befehlen: 22.814.947 Bytes (21,8 MiB), aus der
  `report:`-Zeile von `./scripts/build-bb.sh linux`.
- `./scripts/test-narwal-compat.sh ./akmesh` -> 16 Pruefungen, 0 Fehler.
- Voller Batterielauf: 530 Pruefungen, 0 Fehler. Gruppe narwal mit
  `NARWAL_TEST_NET=1`: 18 Pruefungen, 0 Fehler.
- Referenz auf diesem Host: `docker --version` meldet 5.8.0, `podman --version`
  meldet 5.8.0 - docker ist podmans Shim. `docker ps --format json` gibt ein
  JSON-Array (beginnt mit `[`), 29 Schluessel inklusive `IsInfra`, `Pod`,
  `Namespaces`, `Restarts`; `docker images --format json` gibt ebenfalls ein
  Array, 14 Schluessel mit `Id` und `RepoTags`. Docker selbst schreibt eine
  Zeile je Objekt und nennt Felder `ID` beziehungsweise `Repository`/`Tag` -
  dieser Unterschied ist gemessen, aber auf diesem Host nicht nachpruefbar
  (Stufe C), deshalb prueft die Suite nur gemeinsame Semantik.
- `narwal images --format json`, eine Zeile:
  `{"ID":"7d35925d79eb","Repository":"alpine","Tag":"3.20",...,"Size":"7.8MB"}`.
- `narwal version --format json` fuehrt Client und Server mit derselben Version
  `0.1.0`.
## narwal: exec, load, save (02.12.2026)

- setns-Befund: `unix.Setns(fd, CLONE_NEWNS)` aus Go -> EINVAL, derselbe
  Deskriptor aus python (single-threaded) -> Erfolg, ipc/uts aus Go -> Erfolg.
  Grund: ein Prozess mit mehreren Threads teilt fs_struct; ein Mount-Namespace
  laesst sich dann nicht wechseln. `nsenter -t PID -m` funktioniert.
- docker save alpine:3.20 -> 8.099.840 Bytes; narwal load daraus, danach
  `run --rm alpine:3.20 cat /etc/alpine-release` -> 3.20.10.
- podman save --format oci-archive -> 3.748.352 Bytes; narwal load daraus -> ok,
  Image danach 7,8MB entpackt und lauffaehig.
- narwal save alpine:3.20 -> 8.095.744 Bytes; narwal load daraus -> laeuft;
  `docker load -i` akzeptiert die Datei ("Loaded image").
- compat-Suite: 27 Pruefungen, 0 Fehler (exec, load, save enthalten).
## narwal: tag, inspect, start, restart (02.12.2026)

- compat-Suite mit allen Befehlen: 37 Pruefungen, 0 Fehler.
- tag kostet kein zweites Image: `meine/alpine:test` hat ein Verzeichnis mit
  zwei kleinen Dateien (alias, ref); beide Namen zeigen dieselbe Image-ID.
- start/restart: eine gestoppte Box kommt mit demselben Namen und derselben ID
  zurueck, das Log beginnt neu; start auf eine laufende Box endet mit 1.

## narwal: Doku und Tests nachgezogen (03.12.2026)

- Befehlszahl des Sammelbinarys: `./akmesh gibtsnicht` zaehlt 145 Namen
  (Files and text 65, System 45, Documents 14, Network 10, Services 7,
  Shell 2, Other 1, Containers 1); README sagte vorher 143 und kannte die
  Containers-Gruppe nicht.
- Go-Tests: `GOCACHE=/root/akmesh/.cache go test ./internal/narwal -count=1`
  -> ok, 14 Testfunktionen (davon 8 neu in view_test.go). Die sieben neuen
  Behauptungen wurden einzeln per Sabotage rot gesehen (splitRefLine,
  humanSize, humanAge, statusParts, Alias-Aufloesung, ro-Mount, Netz-Ablehnung).
- Batterie: `./scripts/test-akmesh.sh ./akmesh` -> 537 Pruefungen, 0 Fehler;
  Gruppe narwal offline 17 Pruefungen (`./scripts/test-akmesh.sh ./akmesh -g narwal`).
- Hilfe-Gate: `./scripts/help-audit.sh --check` -> exit 0, narwal jetzt
  enthalten (`narwal --help` 1230 B / 21 Zeilen, `narwal -h` 2117 B / 45
  Zeilen, beide Exit 0). Vorher las das Skript nur die erste OURS_ALL-Zeile,
  also fielen mount und narwal still aus dem Gate.
- Bau: `GOTOOLCHAIN=auto ./scripts/build-bb.sh linux` ->
  report: akmesh 21.8 MiB (22884579 Bytes), dynamisch verlinkt, gestrippt.
- Nebenbefund: `go test ./... -count=1` meldete FAIL in
  TestKillEndsAProcess (kill unter paralleler Last), allein gruen;
  Ticket acmesh-twjt.
- Live-Compat-Suite nach dem Nachzug: `./scripts/test-narwal-compat.sh ./akmesh`
  -> 37 Pruefungen, 0 Fehler, Referenz docker (podman 5.8.0 Shim); deckt pull,
  tag, inspect, start, restart, exec, cp, save, load und ps live ab.

## narwal Box-Netz gebaut (03.12.2026, WSL2 Alpine, als root)

Entscheidung: Stufe 1 ist der klassische Host-Weg (Bridge, veth, eine
Masquerade-Regel); narwal laeuft dafuer als root. pasta bleibt Option
(acmesh-vapx).

    GOTOOLCHAIN=auto ./scripts/build-bb.sh linux
    report: akmesh is 21.9 MiB (22962403 bytes), dynamically linked, stripped

    ./scripts/test-narwal-net.sh ./akmesh
    Pruefungen: 16, Fehler: 0
    (eigenes Netz bolt0, 10.77.0.0/16: net-init, zwei Boxen ping per Name und
     per n2.box, -p 18099:8080 liefert "netz", Port nach dem Stopp zu,
     stop gibt die Adresse frei, start nimmt sie wieder, net-down verweigert
     bei laufenden Boxen und nimmt danach Bridge und veths weg,
     Subnetz-Kollision wird abgelehnt)

    ./scripts/test-akmesh.sh ./akmesh
    542 checks, 0 failures
    (fuenf neue Offline-Pruefungen fuer network ls, kaputtes Subnetz,
     unbekannte net-init-Flagge und -p ohne boxnet)

    ./scripts/test-narwal-compat.sh ./akmesh
    37 checks, 0 failures

    GOCACHE=/root/akmesh/.cache go test ./... -count=1
    alle Pakete gruen

    python3 sabotage_net.py
    alle 11 Sabotagen wurden rot
    (Adressvergabe bei .2, Broadcast, parseNet, hosts-Text, hosts-Datei per
     offenem Handle, splitPort, Doppelvergabe ohne Lock, waitNetReady,
     Gateway .1, Subnetz-Owner, MAC je Netz)

    ./scripts/help-audit.sh --check ./akmesh
    help-audit: every command answers --help except the documented u-root gap

    ./akmesh narwal --help | wc -lc
    21  1230

Gemessen am Host (nur zur Einordnung, nicht Teil der Zusage): `podman version`
5.8.0, `ip_unprivileged_port_start` = 1024, `/usr/bin/pasta` 2025_06_11.

Grenzen des Stands: boxnet braucht root je Start, `-p` ist TCP und bindet auf
0.0.0.0, Ports unter 1024 brauchen weiterhin Root oder ein niedrigeres
`ip_unprivileged_port_start`. Kein DNS-Server: Namen kommen aus `/etc/hosts`.

## WSL-Verwaltung und narwal-Durchreichen (04.12.2026, acmesh-4uu2)

- `./akmesh wsl-list` auf diesem Rechner: vier Distributionen, Default-Stern bei
  Ubuntu-24.04, `akmesh` dabei (Stopped, Version 2). Auch `./akmesh.exe wsl-list`
  antwortet so; damit ist die UTF-16-Entschluesselung von wsl.exe belegt.
- Batterie: Linux 559 Pruefungen 0 Fehler, Windows 408 Pruefungen 0 Fehler;
  `akmesh` 22.3 MiB (23355619 Bytes), `akmesh.exe` 20.2 MiB (21163008 Bytes).
- Ein eigener Go-Test je Weg mit einem Stub statt wsl.exe, weil ein Test nicht auf
  einem Windows-Host laufen kann: 7 in internal/wsl, 10 in internal/wslcmd, 5 in
  internal/wslrun (Pfaduebersetzung, -it abgelehnt, keine Distribution ohne
  Terminal, kein WSL, Distribution ohne /bin/akmesh).
- Offen: die Abnahme am echten Ziel. `/bin/akmesh` in der vorhandenen Distribution
  `akmesh` stammt vom 26.11. und kennt narwal nicht ("command is not present"),
  also muss erst ein frisches Image importiert werden (scripts/make-wsl-image.sh,
  dann wsl-init). Erst danach sind `narwal ps`, `pull` und ein Bind-Mount mit
  C:-Pfad messbar.

## narwal durchreichen: Abnahme am echten Ziel (04.12.2026, acmesh-4uu2)

Gemessen mit einer Test-Distribution `akmesh-test2`, die `wsl-init` selbst
angelegt hat; danach wieder entfernt (`wsl-delete --yes`).

- `./akmesh.exe wsl-init --name akmesh-test2 --tar C:\...\akmesh-wsl.tar` legt an:
  Import, `/bin/akmesh wslconf` als root darin, `wsl --terminate`. Danach
  `wsl -d akmesh-test2 -u root -- id` = `uid=0(root)`, `/etc/wsl.conf` enthaelt
  `[user] default=akmesh`.
- `akmesh.exe narwal ps` (mit `AKMESH_WSL_DISTRO=akmesh-test2`, durch `WSLENV`
  an die Windows-Seite gereicht) druckt die leere Containertabelle, Exit 0.
  Ohne WSLENV sieht der exe die Variable nicht - das ist WSL-Interop, kein Fehler.
- `narwal pull alpine` laedt durch die Distribution (eine Schicht, entpackt);
  `narwal run --rm alpine echo hallo` gibt `hallo`.
- Bind-Mount ueber einen Windows-Pfad: `-v C:\Users\...\akmount:/daten` mit
  `cat /daten/hallo.txt` gibt `durch den mount` - die Uebersetzung nach `/mnt/c`
  greift.
- `akmesh.exe ls C:/Windows/System32/drivers/etc` bleibt auf der Windows-Seite.
- `narwal run -it alpine`: Exit 2, Meldung nennt die Grenze und den Weg ueber
  `wsl -d akmesh-test2`.

Drei Fehler, die erst am echten Ziel sichtbar wurden (alle behoben):

1. `wsl --import` scheitert mit ERROR_PATH_NOT_FOUND, wenn das Install-Verzeichnis
   nicht existiert; wsl-init legt es jetzt an.
2. wsl.exe schreibt eigene Meldungen in UTF-16, reicht aber die Ausgabe des
   Kindes unveraendert durch. Ein pauschaler Decoder zerlegte `hallo` in
   Mojibake, ein pauschales Durchreichen die Fehlermeldungen in `D\0a\0s\0`.
   Jetzt entscheiden die ersten Bytes (NUL-lastig = UTF-16).
3. Windows-Exitcode 0xFFFFFFFF kam als 4294967295 an; alles ueber 255 wird jetzt 1.

## Funktionaler Stand der narwal-Netze (04.12.2026)

Gemessen auf diesem Host, Dienst in der Box jeweils ein lauschender `nc`.

- `none`: keine Adresse ausser `lo`; kein Weg nach draussen (erwartet).
- `host`: die Box sieht die Host-Schnittstelle (`eth2 192.168.178.59/24`), also
  das Host-Netz ohne Trennung.
- `boxnet`: `narwal net-init` legt die Bruecke `nwnarwal0` mit `10.42.0.1/16`
  an, die Box bekommt `10.42.0.2/16`. **Ohne `--egress` kommt sie nicht heraus**
  (gemessen: `wget: download timed out`, `ip_forward=0`, keine MASQUERADE-Regel);
  mit `narwal net-init --net narwal0 --egress` stehen `ip_forward=1` und genau
  eine MASQUERADE-Regel, danach liefert `wget http://example.com` die Seite.
- `boxnet`, eingehend: der Host erreicht die Box nicht. `ping 10.42.0.14` meldet
  100 % Verlust, `ip neigh` zeigt `10.42.0.14 ... INCOMPLETE`, und `-p` auf
  `10.42.0.14:8080` liefert keine Daten, obwohl der Host-Listener steht
  (`:::18182 LISTEN`) und der Dienst in der Box antwortet (`nc` in der Box an
  `127.0.0.1` gibt seine Antwort aus).
- `pasta`: eigene Adresse `10.0.2.15/24`, Standardroute ueber `10.0.2.2`,
  ausgehend samt DNS belegt; eingehend nicht, `-p` ist deshalb abgelehnt (Exit 2).
  ICMP an das pasta-Gateway bleibt unbeantwortet (1 Paket gesendet, 0 empfangen).
- Eigene Netze: `narwal network create testnet` legt sie an, aber
  `narwal run --net testnet` antwortet `--net "testnet" is not supported (none,
  host, boxnet or pasta)` - die angelegten Netze sind fuer `run` nicht nutzbar.

## narwal build: Dockerfile-Kern (04.12.2026, acmesh-r6jt)

Gebaut wird in einem Staging-Verzeichnis, das erst am Ende nach
`images/<key>` wandert; ein Abbruch laesst kein halbes Image zurueck. Die
Basis kommt aus dem Store oder wird gepullt. Jeder `RUN` laeuft in einer Box mit
dem Build-Rootfs als unterer Schicht; was der Schritt in die obere Schicht
schreibt, wird danach in das Rootfs gemischt (Whiteouts inklusive), weil die
Overlay-Mounts im Namensraum des Kindes liegen und von aussen nicht lesbar sind.

Gemessen mit `alpine:3.20` als Basis:

- `narwal build -t bt2:1 --build-arg WHO=Martin .` mit ARG vor und nach FROM,
  `COPY daten/ /daten/`, `ENTRYPOINT ["/bin/sh","-c"]`, `CMD ["ls /daten &&
  echo hallo $WHO"]`, `EXPOSE 8080`, `USER nobody`, `LABEL`: Ausgabe
  `Built bt2:1 (id 96f27f622d5e)`, `narwal run --rm bt2:1` gibt `daten` und
  `hallo Martin`.
- `RUN echo "gebaut am $(date +%Y)" > /app/stamp.txt` landet im Image; ein Lauf
  des Images zeigt `gebaut am 2026` (vorher fehlte die Datei, weil die Box mit
  `--rm` ihr Verzeichnis samt oberer Schicht wegraeumte - jetzt bleibt sie bis
  zum Mischen liegen).
- `narwal save testbuild:1 -o tb1.tar` schreibt 8098304 Bytes.
- Fehlerfaelle, jeweils mit Zeilennummer: `RUN true` ohne FROM -> "must start
  with FROM"; `FOO bar` -> "unknown instruction FOO"; zweites FROM -> "a second
  FROM (multi-stage build) is not supported yet"; `COPY gibtsnicht /x` -> "no
  such file in the build context".
- Neu dazu: `narwal rmi IMAGE` (ohne das waere ein zweiter Bau derselben Marke
  eine Sackgasse); es verweigert, solange eine Box das Image benutzt.

Batterie: Linux 569 Pruefungen 0 Fehler, Windows 408 Pruefungen 0 Fehler,
`help-audit --check` sauber. Groessen: `akmesh` 22.4 MiB (23445731 Bytes),
`akmesh.exe` 20.2 MiB (21173248 Bytes).

Noch nicht: Cache (jeder Bau ist ein Vollbau), Multi-Stage, `ADD` mit URLs,
`.dockerignore`, `HEALTHCHECK`, `SHELL`, `COPY --from`.

## narwal build: Multi-Stage (04.12.2026)

Jede `FROM`-Zeile ist jetzt eine eigene Stufe mit eigenem Rootfs und eigener
Bildkonfiguration. Nur die letzte Stufe wird ein Image; die frueheren existieren,
damit `COPY --from=NAME` aus ihnen lesen kann, und ihr Staging-Verzeichnis wird am
Ende entfernt. `FROM <stufe>` nimmt das Rootfs einer frueheren Stufe als Basis,
`COPY --from=<bild>` liest aus einem Image im Store.

Gemessen, `ms1:1` aus zwei Stufen:

- `FROM alpine:3.20 AS bau` mit `WORKDIR /src` und einem `RUN`, das
  `/out/nachricht.txt` und `/out/liste.txt` schreibt; danach `FROM alpine:3.20`
  und `COPY --from=bau /out/ /app/` plus `COPY --from=alpine:3.20
  /etc/alpine-release /app/version.txt`.
- `narwal run --rm ms1:1` gibt `aus der Bau-Stufe`, dann `liste.txt` und
  `nachricht.txt`, dann `3.20.10` - die Dateien der Bau-Stufe sind da, und die
  zweite Copy-Quelle (ein Image, keine Stufe) auch.
- Die Bau-Stufe ist nicht im Image: `ls /src` meldet "No such file or directory".
- Ein Quellpfad mit Schraegstrich am Ende bedeutet "der Inhalt dieses
  Verzeichnisses" wie bei docker: erst danach landeten die Dateien in `/app`
  statt in `/app/out` (vorher gemessen, dann korrigiert).
- `COPY --from=gibtsnicht` meldet "no stage named ... and no image of that name"
  mit dem Pull-Fehler dahinter, statt still zu scheitern.

Batterie: Linux 571 Pruefungen 0 Fehler (zwei neue fuer Multi-Stage), Windows
408 Pruefungen 0 Fehler, `help-audit --check` sauber. Groessen: `akmesh` 22.4 MiB
(23458019 Bytes), `akmesh.exe` 20.2 MiB (21173248 Bytes).

Still offen: Cache, `ADD` mit URLs, `.dockerignore`, `HEALTHCHECK`, `SHELL`.

## narwal build: .dockerignore (05.12.2026, acmesh-gzo8)

Weil ein Image weitergegeben wird und ein Archiv aus `narwal save` erst recht, ist
`.dockerignore` hier kein Transportfilter wie bei docker, sondern der Schutz davor,
dass `.env`, Schluessel und `.git` in das Image wandern. Gemessen vorher, Kontext
mit `.env`, `.git/HEAD`, `node_modules/a.js`, `COPY * /app/`: im Image lagen
`.env`, `.git`, `Dockerfile`, `app.txt` und `node_modules`.

Die Musterpruefung ist gripgreps Gitignore-Maschine (`glob.Set` aus
`git.site.quack-lab.dev/dave/gripgrep/glob`), nicht ein zweiter Glob: dieselbe
Syntax wie `.gitignore` - verankerte Muster, `**`, `!`-Ausnahmen, Zeichenklassen,
letzte Regel gewinnt. Der Kommentar im Code nennt den Grund: eine getestete
Maschine schlaegt zwei, die auseinanderlaufen.

Gemessen mit `.env`, `.git`, `node_modules`, `*.log`, `!logs/keep.log`:

- `COPY * /app/` legt nur `app.txt`, `logs` und `Dockerfile` ab; `.env`, `.git` und
  `node_modules` fehlen.
- `COPY .env /app/.env` wird mit "excluded by .dockerignore" abgelehnt, also auch
  der ausdrueckliche Weg zu einer ausgeschlossenen Datei.
- `COPY logs/ /app/logs/` bringt mit der Ausnahmen-Regel nur `keep.log`; vorher
  lag `a.log` daneben, weil die Pruefung fuer die Wurzel einer Copy nicht lief -
  gefunden durch diesen Test, korrigiert.
- Eine Regel, die git selbst ablehnt (abschliessender Backslash, offene
  Alternativgruppe), bricht den Bau mit Zeilennummer ab. Eine ungeschlossene
  Zeichenklasse ist dagegen bei gitignore kein Fehler, sondern ein literales `[`.

Batterie: Linux 574 Pruefungen 0 Fehler (drei neue), Windows 408 Pruefungen
0 Fehler, `help-audit --check` sauber. Groessen: `akmesh` 22.4 MiB
(23470307 Bytes), `akmesh.exe` 20.2 MiB (21173248 Bytes).

## narwal build: Cache (05.12.2026, acmesh-ndiv)

Der Vertrag ist absichtlich streng: gecacht wird nur, was vollstaendig gehasht ist,
ein Treffer wird immer angezeigt, und ein kaputter Eintrag heisst neu bauen statt
halb anwenden. Der Schluessel ist eine Kette - Basis-Image (Hash seiner
`image.json`), dann je Instruktion ein Hash ueber den Text davor und den Schritt
selbst; `COPY` geht mit einem Hash der tatsaechlich geschriebenen Dateien ein, damit
eine geaenderte Quelldatei alles dahinter entwertet. Gecacht werden `RUN`-Schritte
(der teure Teil); `COPY` und die Metadateninstruktionen schieben nur die Kette.

Gemessen, Dockerfile mit COPY, `RUN sleep 1`, zweitem RUN:

- Erster Bau: alle Schritte laufen. Zweiter Bau mit gleichem Text: `CACHED step 3/5`
  und `CACHED step 4/5`, Bild identisch.
- `inhalt.txt` geaendert: kein Treffer, alle RUN laufen neu, das Ergebnis enthaelt
  den neuen Inhalt (`verarbeitet` und `zwei`) - die Kette ueber COPY greift.
- RUN-Text geaendert: nur dieser Schritt und die folgenden laufen.
- `--no-cache`: kein Treffer, nichts wird gespeichert.
- Loeschung im Cache: `RUN rm -f /etc/alpine-release`, danach ein zweiter Bau nur
  aus dem Cache - der Lauf zeigt `datei ist weg` und
  `ls: /etc/alpine-release: No such file or directory`, also dieselbe Loeschung.
  Dabei fiel auf, dass overlayfs eine Loeschung hier als Zeichengeraet 0:0 unter
  dem Originalnamen ablegt und nicht als `.wh.`-Datei; beides wird jetzt als
  Loeschung gelesen, und im Cache-Tar wird die 0:0-Form als `.wh.`-Eintrag
  geschrieben, weil `extractLayer` nur diese kennt.
- Absichtlich verfaelschter Eintrag: `does not match its checksum, rebuilding the
  step` - nur dieser Schritt wird neu gebaut, das Bild bleibt korrekt.
- `narwal cache ls` listet Eintraege mit Groesse (z. B. 3.5 KiB, 2.0 KiB),
  `narwal cache prune N` raeumt auf die aeltesten zuerst; `prune 0` leert alles.

Grenze, die bleibt: ein `RUN`, das aus dem Netz holt, ist bei gleichem Text ein
Treffer - wie bei docker. Frische Pakete verlangen `--no-cache`.

Batterie: Linux 576 Pruefungen 0 Fehler (zwei neue: Treffer und `--no-cache`),
Windows 408 Pruefungen 0 Fehler. Groessen: `akmesh` 22.4 MiB, `akmesh.exe`
20.2 MiB (21173248 Bytes).

## narwal build: Formen, die ein Agent schreibt (05.12.2026, acmesh-syvl)

- `RUN ["/bin/sh","-c","echo $GRUSS > /g.txt"]` (Ausfuehrungsform) laeuft, mit
  Argumentersetzung wie bei der Shellform - gemessen: das Bild gibt `hallo welt` aus.
- `ENV GRUSS   hallo welt` (alte Form, ein Paar ohne Gleichheitszeichen) setzt die
  Variable auf den Rest der Zeile; vorher blieb sie still leer.
- `ADD` kann zwei Dinge mehr als `COPY`: ein Archiv wird entpackt (`ADD paket.tgz
  /entpackt/` ergibt `/entpackt/innen.txt`) und eine URL wird geholt
  (`ADD http://127.0.0.1:18411/seite.txt /netz/seite.txt`). Die erste Fassung legte
  das Ziel immer als Verzeichnis an, also `/netz/seite.txt/seite.txt`; Ziel ohne
  Schraegstrich am Ende ist jetzt die Datei selbst.
- `--target bau` baut nur diese Stufe (gemessen: zwei Instruktionen statt vier);
  ein unbekannter Name bricht mit `no stage of that name` ab.
- `--build-arg NAME` ohne Wert nimmt den Wert aus der Umgebung des Aufrufs - wie
  docker; gemessen `NAME=Martin ... --build-arg NAME` ergibt `name=Martin`.

Batterie: Linux 578 Pruefungen 0 Fehler, Windows 408 Pruefungen 0 Fehler.

## narwal compose: config liest und prueft die Datei (05.12.2026, acmesh-ovi1)

Erster Schritt des Compose-Teils: `narwal compose [-f FILE] config` liest
compose.yaml (sonst compose.yml, docker-compose.yml, docker-compose.yaml), prueft
sie und gibt aus, was verstanden wurde. Gestartet wird noch nichts; `up`, `down`,
`ps` und `logs` sagen ausdruecklich, dass sie noch nicht gebaut sind, statt etwas
vorzutaeuschen.

Verstanden werden `name`, `services` (image, build mit context/dockerfile,
command und entrypoint in Kurz- und Listenform, environment als Abbildung und als
KEY=VALUE-Liste, ports, volumes, networks, depends_on, restart, container_name,
working_dir, user, hostname), `networks` und `volumes`. Unbekannte Schluessel
werden mit Zeile abgelehnt (`field irgendwas not found in type
narwal.composeService`), damit eine stillschweigend ignorierte Zeile nicht ein
anderes Bild baut als die Datei beschreibt.

Geprueft und gemessen mit einer Beispieldatei (zwei Dienste, Netz, depends_on,
Ports, environment in beiden Formen):

- `config` gibt den gelesenen Plan in fester Ordnung aus.
- Dienst ohne `image` und ohne `build` -> `needs image or build`.
- `depends_on: [cache]` ohne solchen Dienst -> `depends_on "cache", which is not a
  service here`.
- `53:53/udp` -> `only tcp is supported`.
- `volumes: ["nur-ein-pfad"]` -> `want source:target`.
- Unbekannter Schluessel -> Fehler mit Zeile.

Abhaengigkeit: `gopkg.in/yaml.v3` (MIT wie die anderen, siehe
docs/design/akmesh.md).

Batterie: Linux 581 Pruefungen 0 Fehler (drei neue fuer compose), Windows 408
Pruefungen 0 Fehler. Groessen: `akmesh` 22.8 MiB (23871715 Bytes), `akmesh.exe`
20.2 MiB (21181952 Bytes).

## narwal compose: up, down, ps und die DROP-Regeln (05.12.2026, acmesh-nt1y)

`narwal compose up -d` legt das Projektnetz an (genau eine `netInit`-Runde, also
auch das DROP-Paar je Brückenpaar, wie docker seine Netze voneinander haelt),
startet die Dienste in depends_on-Reihenfolge ab, gibt jedem die Dienstnamen als
Alias in der Hosts-Datei des Netzes, und schreibt einen Zustand, damit `down`
wiederfindet, was `up` gebaut hat. `down` stoppt und entfernt die Boxen in
umgekehrter Reihenfolge und loescht das Netz, das up gebaut hat. `ps` gibt je
Dienst eine JSON-Zeile aus (Name, Service, Image, ID, State, Health, ExitCode,
CreatedAt, RunningFor, Ports, Networks, Labels), wie `docker compose ps
--format=json`.

Gemessen an einem Projekt `demo` mit `web` (build) und `db` (image) im Netz
`vorn`, `depends_on: [db]`:

- `up -d` startet `db` zuerst, dann `web` (genau die Reihenfolge aus depends_on).
- `iptables -S FORWARD` zeigt `-A FORWARD -i nwvorn -o nwnarwal0 -j DROP` und
  `-A FORWARD -i nwnarwal0 -o nwvorn -j DROP` - die Trennung, die docker ueber
  seine Treiber stellt, steht hier als explizite Regel.
- Port 18420 vom Host verbindet (Python-Connect 5 von 5 mal 0), also der
  Weiterleiter steht und das Host-Port-Flag greift.
- In `web` loest `db` auf `10.43.0.3` auf; `/etc/hosts` enthaelt
  `10.43.0.3 db db db.box db.narwal` und `10.43.0.2 web web web.box web.narwal`.
- Aus narwal0 heraus ist `10.43.0.3` nicht erreichbar (100 % Paketverlust) - die
  DROP-Regel greift.
- `ps --format=json` liefert zwei Objekte, `web` mit `State running` und
  Ports-Eintrag `{PrivatePort 9000, PublicPort 18420, Type tcp, IP 0.0.0.0}`.
- `down` entfernt beide Boxen und das Netz; im Store bleibt nur `narwal0`.

Drei Fehler, die die Messung gefunden hat:

1. Die erste Fassung allokierte die IP erst nach dem Start. Die Box weigerte sich
   mit `network: "" is not an address`. Die Vergabe muss vor dem Start stehen.
2. Ein zweites `up` brach an einer schon gebauten Marke ab ("exists already").
   docker baut neu oder nutzt das Vorhandene; hier wird ein vorhandenes Image
   wiederverwendet, `--force` baut neu.
3. Ein abgebrochenes `up` hinterliess Boxen ohne Zustandsdatei, sodass `down`
   sie nicht fand. Der Zustand wird nach jedem Dienst geschrieben.

Batterie: Linux 581 Pruefungen 0 Fehler (zwei neue: up/down/ps an einer echten
Bruecke, dazu ein Zyklus-Test in Go), Windows 408 Pruefungen 0 Fehler,
`help-audit --check` sauber. Groessen: `akmesh.exe` 20.2 MiB (21181952 Bytes).
Noch offen: `restart`-Richtlinien, healthcheck und das Warten darauf, `logs`,
`exec`, `build --pull`, `restart` pro Dienst.

## narwal compose: logs, exec, force-recreate, orphans, rmi (05.12.2026, acmesh-ddca)

- `narwal compose logs [DIENST]` gibt je Dienst eine Zeile `web |` und dahinter die
  der Box gesammelten Zeilen aus (gemessen: `web-zeile-1`, `web-zeile-2`).
- `narwal compose exec DIENST CMD` laeuft ueber die vorhandene `narwal exec`-
  Maschine in der Box des Dienstes (gemessen: `exec web cat /marke.txt` ergibt
  `web-bild`).
- `up --force-recreate` stoppt einen laufenden Dienst, baut sein Bild neu und
  startet ihn wieder (gemessen). docker kennt kein `--force-reload`; der Name wird
  als Alias angenommen, weil er so getippt wird.
- `up --remove-orphans` entfernt Boxen von Diensten, die nicht mehr in der Datei
  stehen (gemessen: `db` aus der Datei entfernt, `Removed db`, danach kein
  `db`-Eintrag mehr in `ps -a`).
- `down --rmi local` entfernt die Bilder, die das Projekt gebaut hat (gemessen:
  `demo-web` weg).
- Port-Probe mit Geduld: der Weiterleiter der alten Box prueft nur alle 500 ms,
  ob seine Box noch lebt, und gibt den Port erst dann frei. Die Probe versucht
  jetzt 12 mal mit 200 ms Abstand, statt sofort zu scheitern (gemessen: ohne das
  gibt force-recreate `bind: address already in use`).
- Ein abgebrochener Start schreibt den Zustand nicht mehr leer ueber den alten:
  er wird mit den frueher gestarteten Diensten gemergt, damit `down` sie findet
  (gemessen: nach einem Abbruch findet down beide Boxen).

Batterie: Linux 581 Pruefungen 0 Fehler, Windows 408 Pruefungen 0 Fehler. Der
up/down-Teil der Batterie braucht eine echte Bruecke und laeuft nur, wenn eine
da ist; der Beleg oben stammt aus dem Lauf am echten Ziel.

## narwal compose: restart-Richtlinien und healthcheck (05.12.2026, acmesh-cjlk)

- `healthcheck` mit test, interval, timeout, retries, start_period wird wie bei
  docker in der Box ausgefuehrt und waehrend up abgefragt. `depends_on` mit
  `condition: service_healthy` wartet, bis die Abhaengigkeit healthy meldet
  (gemessen: `db healthy` erschien vor `Started web`).
- `restart` mit no, always, unless-stopped, on-failure wird beim Anlauf
  angewendet: ein Dienst, der sofort abstirbt, wird bis zu dreimal neu gestartet
  (gemessen: `flaky` mit exit 3 und on-failure). Ein Dauer-Watcher ueber den
  Start hinaus gibt es nicht: was dauernd liest, laesst sich nicht abschalten.
  Die Richtlinie greift also auch beim naechsten up.
- Die Gesundheits-Abfrage wartet, bis die Box antwortet. Wer zu frueh in einen
  Namensraum tritt, sieht noch den Host-Root (gemessen 05.12.2026: `cat
  /marke.txt: No such file` direkt nach up).
- `compose exec web sh -c '...'`nimmt die Flags des Befehls an. Vorher: `unknown
  flag "-c"`, weil der eigene Parser sie frass, bevor exec sie sah.
- Der Exit-Code steht in der Status-Datei der Box, nicht im laufenden Feld des
  ps; on-failure las zuvor den falschen Code (0 statt 3).

Batterie: Linux 581 Pruefungen 0 Fehler, Windows 408 Pruefungen 0 Fehler,
`go test ./internal/narwal/` gruen, `help-audit --check` sauber.

## narwal compose: profiles und deploy-Verweis (05.12.2026, acmesh-hjj7)

- `profiles` mit `--profile NAME`: Ein Dienst mit Profil startet nur, wenn sein
  Profil gewählt wurde; sonst meldet up `Skipped debugger (profile debug, not
  selected)`. ps sieht dieselbe Auswahl (gemessen: ohne --profile nur `web`,
  mit `--profile debug` beide).
- `deploy` wird vor dem strengen Leser abgefangen und mit
  `deploy is cluster placement and narwal does not run clusters; use docker
  instead` beantwortet. Ohne den Vorab-Schritt meldete der YAML-Leser
  `field replicas not found` statt der ehrlichen Antwort.
- docs/design/narwal-compose-support.md grenzt ab, was geht, was abgelehnt
  wird und was nicht erzwungen wird: Speich- und CPU-Grenzen, Geraete,
  privileged, cap_add, benannte Volumes, include,
  service_completed_successfully und mehr. Grundregel: Was nicht geht und
  stattdessen still waere, wird abgelehnt.

Batterie: Linux 581 Pruefungen 0 Fehler, Windows 408 Pruefungen 0 Fehler,
`go test ./internal/narwal/` gruen, `help-audit --check` sauber.

## narwal compose: Teilzustand und Health-Race (06.12.2026)

Szenario mit drei abhaengigen Diensten: docs/narwal-compose-dogfood.md.

Vor dem Fix (akmesh vom 06.12. 13:33, Befehl `narwal compose up -d` mit einem
cache, dessen Healthcheck nie gruen wird):

    Started db (db) / db starting
    Started cache (cache) / cache starting
    narwal compose: service "cache": health check did not pass within 2s (2 attempts)
    Exit 1
    narwal compose ps --format=json   -> api/cache/db alle "created", ID leer
    narwal compose down               -> "narwal compose: this project is not up"
    narwal ps --format json           -> cache und db "running"

Nach dem Fix, gleicher Ablauf:

    narwal compose ps --format=json | jq -sr '.[] | [.Service,.State,.Health] | @tsv'
    api	created
    cache	running	unhealthy
    db	running	healthy
    narwal compose down               -> Removed db, Removed cache; danach 0 Boxen

Health-Race, drei Laeufe mit `narwal compose up -d --force-recreate`:

    run 1: exit=0 healthy=3 starting=0
    run 2: exit=0 healthy=3 starting=0
    run 3: exit=0 healthy=3 starting=0

Vor dem Fix schwankte dieselbe Datei zwischen "api healthy" und "api starting".
Groesse unveraendert: `report: akmesh is 22.9 MiB (24023267 bytes), dynamically
linked, stripped` aus `./scripts/build-bb.sh linux`.

## narwal compose ps: Health live gemessen (06.12.2026, acmesh-o3rf)

Vorher las ps Health aus der State-Datei. Repro: up, dann die Marke in der Box
entfernen (`narwal exec api rm -f /tmp/api.up`). Die Datei sagte weiter

    jq -c .health /root/.cache/narwal/compose/dogfood.json
    {"api":"healthy","cache":"healthy","db":"healthy"}

ps nach dem Fix:

    narwal compose ps --format=json | jq -sr '.[] | select(.Service=="api") | .Health'
    unhealthy

Marke zurueck (`narwal exec api touch /tmp/api.up`), ps wieder healthy.
Dauer mit `time narwal compose ps --format=json`:

    gesund (drei Dienste, alle healthy)      0m0.031s
    ein kranker Dienst (vier Proben)         0m0.658s

## narwal exec ohne nsenter (06.12.2026, acmesh-yiqv)

Frage: welche Sichten kann ein Go-Prozess ohne nsenter betreten? Probe unter
/root/.hermes/cache/scratch/nwalprobe (eigener Prozess je Pruefung), Kernel
6.18, Box `alpine`, als root:

    uts          verbunden, nodename=narwal
    ipc          verbunden
    pid          setns ok, wirkt nur auf Kinder; Kind im Box-pid-Namespace
                 (pid 14/23/26 dort), Box-/proc lesbar
    mnt          setns(mnt): invalid argument
    mnt-unshare  verbunden, Dateibaum=box-root        (nach unshare(CLONE_FS))

Zwei Fallen, gemessen und behoben:
- Die Namespaces gehoeren dem THREAD, der setns ruft. Ohne
  runtime.LockOSThread forkt os/exec von einem anderen Thread, das Kind erbt
  den alten nsproxy und laeuft im Host (hostname <Rechnername>, Host-/tmp).
- Die Namenssuche muss ueber den PATH der BOX gehen; exec.LookPath scheiterte
  in diesem Prozess auch fuer /bin/true, obwohl es im verbundenen Baum liegt.
  lookInBox stattet den PATH der Box selbst ab.

Ergebnis in narwal (exec.go, Fallback ohne nsenter):
- exec in der Box ohne nsenter im PATH: pid=26 (Box), hostname=api,
  Exit 3 wird durchgereicht; /proc/self funktioniert.
- compose mit PATH nur aus akmesh-Symlinks (kein nsenter):
  `narwal compose up -d --force-recreate` -> db healthy, cache healthy,
  api healthy, jq-Gate Exit 0.
Vorher scheiterte derselbe Lauf an jedem Healthcheck mit
"narwal exec: no such file or directory".

## narwal: USER, compose `user:` und `-u` (06.12.2026)

Gemessen am Binary (`bin/narwal`), `NARWAL_ROOT=/root/.hermes/cache/scratch/narwal-root`,
WSL2 Alpine, als root, Kernel 6.18.

- Vorher, aus dem Code: `compose.yaml` las `user:` ein und benutzte es nie;
  `build.go` gab `cfg.Config.User` an `runInRootfs` weiter, und dort fiel es weg,
  weil `runSpec` kein User-Feld hatte. Jede Box und jedes `RUN` lief als root.
- `compose.yaml` mit `user: "1000:1000"` und
  `command: ["sh", "-c", "echo uid=$(id -u) gid=$(id -g); touch /etc/x"]` ->
  Log der Box: `uid=1000 gid=1000` und `touch: /etc/x: Permission denied`.
  Die Rechte sind wirklich weg, nicht nur die id gesetzt.
- Dockerfile `FROM alpine`, `RUN echo root-uid=$(id -u)`, `USER 1000:1000`,
  `RUN echo user-uid=$(id -u)` -> `root-uid=0`, `user-uid=1000`; anschliessend
  `narwal run --rm uimg:latest sh -c 'echo bild-uid=$(id -u)'` -> `bild-uid=1000`.
  `USER` wirkt also auf die folgenden `RUN` und landet in der Image-Config.
- Name statt Zahl: `RUN adduser -D app`, `USER app` ->
  `RUN id -u; id -gn` gibt `1000` und `app`;
  `narwal run --rm -u app uimg2:latest sh -c 'id -u; id -gn'` -> `1000`, `app`.
- Unbekannter Name: `USER ghost` bricht den Build ab mit
  `user "ghost" is not in the image's /etc/passwd; use the numeric id ("1000:1000") or create the account in the image`,
  `narwal build: line 3: RUN true: exit code 125`. `narwal run -u ghost alpine true`
  gibt dieselbe Meldung.
- `narwal run -d --name ubox -u 1000 alpine sleep 60`, dann `narwal stop ubox` ->
  Exit-Code 143 im Box-Verzeichnis; der Init kann die Box also auch als uid 1000
  noch beenden.

Warum die Aufloesung im Elternprozess steht: der User-Namespace mappt die ids beim
Klonen (vorher ist nur `0` gemappt, deshalb scheiterte `setgroups` mit
`operation not permitted`). Nachtraeglich laesst sich keine id hinzufuegen. Ein
nicht-root Host hat nur eine id zu vergeben; dort verweigert narwal `user:` mit
Begruendung, statt still als root zu starten (nicht gemessen, weil dieser Rechner
als root laeuft).

## narwal: -d-Boxen und ihre Netzadresse (06.12.2026)

Netz `nstale` (10.43.0.0/16), Box `alpine sleep 1..2`, `NARWAL_ROOT` wie oben,
WSL2 Alpine als root. Gezaehlt mit `grep -c '"NAME"' $NARWAL_ROOT/net/nstale.json`
und `ip -o link show`.

- Alter Stand, Binary von HEAD: `narwal run -d --name st2 --net boxnet --network nstale`,
  Ende abwarten, `narwal ps` -> der Eintrag bleibt stehen: `"st2": "10.43.0.2"`.
- Neuer Stand: derselbe Ablauf, `narwal ps` -> 0 Eintraege; auch ohne ps raeumt der
  naechste Start im selben Netz auf (s1 nach dem Ende noch 1 Eintrag, nach dem
  Start von s2 nur noch s2).
- Das veth verschwindet schon mit dem Netz-Namespace der Box: waehrend die Box
  laeuft gibt es die Schnittstelle `nv...`, nach ihrem Ende zaehlt
  `ip -o link show` 0 davon. Liegen bleibt also die Adresse und die Zeile in der
  hosts-Datei des Netzes, nicht die Schnittstelle.

## narwal: exec in einer Box, die als Nutzer laeuft (06.12.2026)

Boxen `ub` (`run -d --name ub -u 1000 alpine sleep 120`) und `rb` (ohne -u),
`nsenter` liegt unter /usr/bin/nsenter, `NARWAL_ROOT` wie oben, als root.

- Alter Stand (Binary von HEAD): `narwal exec ub id -u` -> `0`, also root in einer
  Box, die als 1000 gestartet wurde.
- Neuer Stand: `narwal exec ub id -u` -> `1000`; `narwal exec ub sh -c 'touch /etc/x'`
  -> `touch: /etc/x: Permission denied`; `narwal exec rb id -u` -> `0`;
  `narwal exec -u 1000 rb id -u` -> `1000`;
  `narwal exec -u app rb true` -> `user "app" is not in the image's /etc/passwd; ...`.
- Fuer Boxen mit Nutzer wird nsenter nicht mehr benutzt: nsenter kann den
  User-Namespace nicht betreten, die ids werden im Fallback-Pfad per Credential
  am Kindprozess gesetzt.

## narwal build gegen docker und podman (06.12.2026)

Referenz: Auf diesem Rechner ist /usr/bin/docker ein Skript, das "Emulate Docker
CLI using podman" meldet und dann podman 5.8.0 aufruft. Echter docker war nur
erreichbar, indem er in einem podman-Container lief:
`podman run --privileged -d --name dindref docker:27-dind`, danach
`podman exec dindref docker version` -> Server 27.5.1 (BuildKit). Projekt per
`podman cp` hinein, gebaut mit `docker build --no-cache -t mcpprobe:latest /src`
beziehungsweise `podman build` und `narwal build`.

Projekt (7 Anweisungen): FROM alpine:3.20, ENV A=1 B=2, WORKDIR /w,
RUN echo run-narwal > /a && cat /a, COPY datei.txt /w/kopie.txt, EXPOSE 8080,
ADD lokal.txt /w/.

Ausgabeform
- podman (und altes docker) drucken "STEP n/m: <Anweisung>" fuer jede
  Anweisung; narwal druckte nur FROM und RUN. Behoben: jede Anweisung bekommt
  ihre Zeile, Cache-Treffer melden "--> Using cache".
- BuildKit (docker 27.5.1) druckt gar keine "Step"-Zeile: "#6 [2/5] WORKDIR /w",
  Fortschrittszeilen zum Layer-Download, "#10 exporting to image". Das ist ein
  anderer Drucker, keine andere Semantik; narwal bildet ihn nicht nach (offen,
  als Satz hier statt als Nachbau).
- narwal kennt keine Image-ID je Schritt ("--> e082da4cd1cf" bei podman); die
  Kette wird gehasht, nicht pro Schritt veroeffentlicht.
- Entschieden (06.12.2026): die Abweichung bleibt. narwal druckt die Zeilen von
  podman und altem docker; die BuildKit-Form mit Fortschritts- und Exportzeilen
  waere ein eigener Nachbau, und niemand scriptet gegen diese Zeilen.

Zeiten, gleiches Projekt, gleicher Rechner
- narwal --no-cache 0,35 s; narwal mit Cache 0,07 s.
- docker 27.5.1 in podman --no-cache 11,59 s; mit Cache 1,00 s. Die Zahl
  enthaelt den Aufrufweg durch podman exec und BuildKits Export; sie ist
  nicht als "docker ist 30-mal langsamer" zu lesen, sondern als Groessenordnung
  fuer denselben Build.

Ergebnis, geprueft am laufenden Image
- ENV A=1 B=2, ENV OLD 1 (alte Form), WORKDIR /w und WORKDIR sub (relativ, wird
  /sub), RUN in Exec-Form ["sh","-c","pwd"], COPY, ADD einer Datei und ADD eines
  tar.gz (entpackt: /opt/datei.txt) liefern bei narwal und docker denselben
  Inhalt; `pwd` in beiden /sub, `echo $OLD` in beiden 1.
- EXPOSE und LABEL landeten vorher nirgends; jetzt in der Image-Config und in
  `narwal inspect` sichtbar (8080/tcp, 9090/tcp, Label org.owner=probe),
  MAINTAINER als author.
- Ein Tag, der schon existiert, wurde frueher abgelehnt ("remove it with narwal
  rmi"); jetzt ersetzt build ihn wie docker, ausser eine Box benutzt das Image.
- Fehlermeldung bei fehlgeschlagenem RUN: narwal "narwal build: line 2: RUN ...
  exit code 3" (Exit 1), docker "#5 ERROR: process \"/bin/sh -c ...\" did not
  complete successfully: exit code: 3". Beide nennen den Exit-Code; narwal
  zusaetzlich die Zeile.

## narwal: die WSL-Befehle in narwal, 06.12.2026

Aus akmesh kopiert (Import-Pfade geaendert, sonst nichts), danach die Namen von
akmesh auf narwal umgestellt: Distro "narwal", Nutzer "narwal", /bin/narwal,
narwal-wsl.tar. Ausprobiert auf diesem Rechner (WSL2, Linux-Seite), Binary mit
go build -o bin/narwal ./cmd/narwal:

- `narwal wsl-list` -> vier Zeilen aus dem echten wsl.exe ueber Interop:
  Ubuntu-24.04, alpine, golang, akmesh. Exit 0. Der Aufrufweg steht also, auch
  wenn er hier ueber Interop und nicht im Windows-Prozess laeuft.
- `narwal wsl-init --help` -> Usage-Zeile, Exit 0.
- `narwal wsl-init --tar /tmp/narwal-min.tgz` -> "wsl-init: LOCALAPPDATA is not
  set; name a directory with --dir". Der Weg bis dorthin (wsl.Available,
  Registrierung geprueft) laeuft also; LOCALAPPDATA gibt es nur unter Windows.
- `narwal --help` hat einen Abschnitt "Windows (WSL)" mit den fuenf Befehlen.
- GOOS=windows go build ./... und GOOS=darwin leer; die Tests aller vier Pakete
  gruen, der UTF-16-Test mit "narwal" statt "akmesh" als Fixture.

Nicht gemessen: der Windows-Prozess selbst und ein echter Import; dafuer fehlt
Windows an dieser Stelle.

## narwal: narwal.exe legt eine WSL-Distro an und startet darin eine Box (07.12.2026)

Gemessen ueber Interop von der Alpine-WSL-Distro aus, also als echter
Windows-Prozess: `/tmp/narwal.exe ...`. Binary mit
CGO_ENABLED=0 GOOS=windows go build -trimpath -ldflags "-s -w" -> 2,5 MB.

1. Rootfs ohne Shell (nur /bin/narwal, passwd, group, CA, resolv.conf, leere
   Verzeichnisse, 3,7 MB tgz): `wsl-init` importiert, aber jeder Start endet mit
   `<3>WSL (9 - Relay) ERROR: CreateProcessCommon:881: execvpe(/bin/sh) failed`.
   Auch mit ausdruecklichem Kommando (`wsl -d X -u root -- /bin/narwal version`),
   also verlangt WSL selbst eine Shell. Die Antwort auf "reicht das Binary?" ist
   damit: nein.
2. Rootfs mit busybox-static (apk fetch busybox-static, 1,05 MB, static-pie) als
   /bin/busybox und /bin/sh -> busybox, plus Nutzer narwal: tgz 4,3 MB.
   - `narwal.exe wsl-init --name narwal-probe --dir ... --tar ... --user narwal`
     laeuft durch: wsl --import, wslconf im neuen System, Meldung mit dem
     Aufrufweg `wsl -d narwal-probe`.
   - `wsl -d narwal-probe -u root -- /bin/narwal version` -> `narwal 0.1.0`.
   - `wsl -d narwal-probe -u narwal -- sh -c 'echo $HOME'` -> /home/narwal
     (busybox hat nur sh verlinkt, `id` fehlt daher als Applet).
   - `wsl -d narwal-probe -u root -- /bin/narwal run --rm --net host alpine echo
     distro-ok` -> zieht alpine, entpackt, und die Box gibt `distro-ok` aus.
     Damit ist der ganze Weg belegt: narwal.exe -> wsl-init -> wsl --import ->
     /bin/narwal -> Pull -> Box.
   - `narwal.exe wsl-delete --name narwal-probe --yes` -> "narwal-probe is gone";
     das Verzeichnis bleibt wie dokumentiert und wurde von Hand entfernt.
3. Laerm am Rand, nicht behoben: `wsl: Failed to translate 'C:\...'` fuer jeden
   Windows-PATH-Eintrag und `wsl: Failed to mount C:\` in der neuen Distro. Beides
   kommt von geerbter Windows-Umgebung und Automount, nicht von narwal; die Box
   selbst laeuft unbeeinflusst.

Beim Bau zu beachten: Linux-Binary statisch (CGO_ENABLED=0), sonst fehlt der
musl-Lader im Rootfs (`chroot: can't execute /bin/narwal`), und das tgz
ausdruecklich aus den genannten Pfaden packen, nie aus dem Home.

## narwal: eine Distro ohne Shell, und WSL faengt jede Zeile in sh -c (07.12.2026)

Frage war, ob WSL eine echte sh braucht oder ob das Binary allein reicht. Antwort:
WSL braucht fuer den Aufrufweg mit `--` eine funktionierende sh, fuer `--exec`
keine. Beides gemessen, mit einer Attrappe (/bin/sh = kleines Go-Programm, das
seine Argumente auf stderr schreibt):

- Attrappe als /bin/sh: `wsl -d X -u root -- /bin/narwal version` ruft sie mit
  `["/bin/sh" "-c" "/bin/narwal version"]`; `wsl -d X -u root` (ohne Kommando)
  mit `["-sh"]`. WSL setzt also selbst sh -c davor, immer.
- Ein Rootfs ohne sh startet gar nichts: `execvpe(/bin/sh) failed`.
- `wsl -d X -u root --exec /bin/narwal version` (und `-e`) startet das Programm
  direkt, ohne Shell, exit 0.

Umgestellt: internal/wsl.Run nutzt jetzt `--exec` statt `--`, und wslruns Pruefung
"ist das unsere Distro" startet `/bin/narwal version` statt `test -x /bin/narwal`
(test ist ein eigenes Programm und fehlte im Rootfs).

Gemessen mit einem Rootfs aus nur: /bin/narwal (statisch), /etc/passwd, /etc/group,
/etc/resolv.conf, /etc/ssl/certs/ca-certificates.crt, leere Verzeichnisse
/proc /dev /tmp /root. Keine Shell, kein busybox, tgz 3,7 MB.
`narwal.exe wsl-init --name narwal --dir ... --tar ... --user narwal` lief durch
(wslconf im neuen System), danach:

- `narwal.exe version` -> `narwal 0.1.0` (durch die Route nach /bin/narwal)
- `narwal.exe ps` -> Kopfzeile
- `narwal.exe run --rm --net host alpine echo ohne-sh` -> zieht alpine, entpackt,
  Box gibt `ohne-sh` aus. Eine Box in einer WSL-Distro ohne jede Shell.
- `narwal.exe wsl-delete --name narwal --yes` -> "narwal is gone"

Laerm, nicht behoben: `wsl: Processing /etc/fstab with mount -a failed` und
`Failed to mount C:\` je Start - die Distro hat kein mount und keine fstab;
Automount von C: bleibt erwuenscht, weil narwal Windows-Pfade nach /mnt/c
uebersetzt. `wsl -d narwal` ohne Kommando und ohne --exec funktioniert nicht; das
ist die Grenze einer Distro ohne Shell und steht so in der Doku.

Nebenbei gefunden: wslrun gab `/bin/narwal <cmd> <args>` weiter, in akmesh richtig
(das Programmpaket braucht seinen Werkzeugnamen), fuer narwal.exe falsch - es
startete `narwal narwal ps`. Jetzt geht nur noch der Unterbefehl hinein.

## narwal: ein narwal.exe, das sein Rootfs mitbringt (07.12.2026)

scripts/make-narwal-distro.sh baut das Rootfs aus einer Scratch-Verzeichnis-Kopie:
/bin/narwal (CGO_ENABLED=0, -trimpath, -s -w), /etc/passwd, /etc/group,
/etc/shadow, /etc/ssl/certs/ca-certificates.crt, leere /proc /dev /tmp /root
/home/narwal /var/tmp. Keine Shell, kein busybox. Gepackt mit
`tar --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner`, also
reproduzierbar.

- Lauf 1 und Lauf 2: 3668500 Bytes, gleiche sha256 (54a78d19...). Der Bau ist
  byte-gleich, solange das Binary gleich ist.
- `--embed` legt dieselbe Datei nach cmd/narwal/distro/narwal-wsl.tgz; der Bau-Tag
  narwal_distro bettet sie per go:embed ein. Ohne den Tag baut alles wie vorher,
  und wsl-init verlangt --tar.
- narwal.exe mit Einbettung: 6,1 MB (vorher 2,5 MB).
- Am echten Ziel ueber Interop: `narwal.exe wsl-init --name narwal --dir ...`
  ohne --tar -> Distro aus dem eingebetteten Rootfs angelegt, dann
  `narwal.exe version` -> 0.1.0, `ps` -> Kopfzeile,
  `run --rm --net host alpine echo eingebettet-ok` -> eingebettet-ok.
  `wsl-delete --yes` -> "narwal is gone", Temp-Verzeichnis weg, wsl-list wieder
  bei den vier vorhandenen Distros.
- Test TestInitUsesEmbeddedTar: ohne eingebettetes Rootfs faellt Init auf die
  Datei neben dem Programm zurueck und scheitert hier, mit Einbettung importiert
  es den Inhalt und laesst die geschriebene Datei nicht liegen.

Offen und ehrlich: das tar ist Bauausgabe und liegt nicht in git; ein Release muss
`--embed` vor dem Windows-Bau laufen lassen. `wsl -d narwal` ohne Kommando hat
keine Shell (by design, siehe Abschnitt "eine Distro ohne Shell").

## narwal: /mnt/c in der Distro, also Windows-Dateien ohne Spiegeln (07.12.2026)

Befund vorher: die Pfaduebersetzung (C:\x -> /mnt/c/x) gab es, aber /mnt/c war leer.
WSL mountet C: nicht selbst, sondern ruft beim Start
`/bin/mount --internal-only -t drvfs C: /mnt/c -o ...`; die schlanke Distro hatte
kein mount, also blieb der Punkt leer (`wsl: Failed to mount C:\` bei jedem Start).

Behoben mit akmeshs mount (internal/mount, 208 Zeilen, nur golang.org/x/sys):
uebernommen, cmd/mount als /bin/mount ins Rootfs, leeres /etc/fstab dazu, /mnt
angelegt. tgz 3668500 -> 4534480 Bytes (mount kostet 0,87 MB), narwal.exe 6,1 -> 7,0 MB.

Am echten Ziel ueber Interop, Distro aus dem eingebetteten Rootfs:
- `wsl: Failed to mount C:` und `Processing /etc/fstab ... failed` sind weg.
- `narwal build -t probe-img 'C:\Users\...\narwal-ctx'` liest den Dockerfile und
  COPY probe.txt aus Windows, baut, und `narwal run --rm --net host probe-img`
  gibt `hallo-von-windows` aus. Ein Build-Kontext auf der Windows-Seite, ohne
  dass etwas kopiert oder gespiegelt wird.
- `narwal cp 'C:\...\probe.txt' box:/tmp/rein.txt` -> `exec box cat /tmp/rein.txt`
  gibt `hallo-von-windows`.
- `narwal cp box:/p.txt 'C:\...\raus.txt'` -> Datei liegt auf C:, Inhalt stimmt.

Dabei ein zweiter echter Fehler gefunden: wslruns Terminal-Schutz hielt jedes
`-t` fuer ein TTY-Flag und lehnte `narwal build -t x` mit der Terminal-Meldung ab;
im Windows-Fall haette niemand je ein Image benennen koennen. Jetzt prueft er nur
bei run und exec. Test: TestBuildTagIsNoTerminalFlag.

Grenze: Schreibzugriff von /mnt/c in eine Box bleibt der Umweg ueber cp; ein
Bind-Mount (-v) hat narwal auf beiden Seiten nicht, das ist keine Windows-Frage.

## narwal: Wechsel- und Netzlaufwerke (07.12.2026)

Frage: geht ein Build von einem USB-Stick? Windows meldet hier C: (fest), D: (ein USB-Stick,
Wechsel), E: (eine Karte, Wechsel), W:/X:/Z: (Netz). In der narwal-Distro war
nur /mnt/c da; `wsl --terminate narwal` aenderte daran nichts. WSL haengt beim
Start nur feste Laufwerke ein, Wechselmedien nicht.

Ein Nachmount zur Laufzeit gelingt: `/bin/mount -t drvfs D: /mnt` hat /mnt zum
Stick gemacht. Er scheiterte zuerst nur am Zielpunkt ("/mnt/d fehlt"), weil
WSL den Punkt beim Start anlegt und ein nachgemountetes Laufwerk keinen hat.

Behoben in zwei kleinen Schritten:
- `internal/mount`: ein fehlender Zielpunkt wird angelegt (ensureTarget), dann
  haengt mount.drvfs wie bei C:.
- `internal/wslrun`: die Argumente werden auf Windows-Pfade geprueft; fuer jedes
  Laufwerk, das in der Distro fehlt (Blick ueber \\wsl.localhost, ohne shell),
  wird `/bin/mount -t drvfs <X>: /mnt/<x>` nachgeholt. Probe vor dem Befehl, kein
  zweiter Lauf. Scheitert das (Netzlaufwerk), kommt eine Zeile statt eines
  stillen Fehlers.

Gemessen am Ziel, Distro aus dem eingebetteten Rootfs:
- `narwal build -t x 'D:\'` vorher: `stat /mnt/d: no such file or directory`;
  jetzt: `open /mnt/d/Dockerfile: no such file or directory` - das Laufwerk ist
  da, nur der Dockerfile fehlt.
- `narwal build -f 'D:\code.py' -t x 'D:\'` liest die Datei vom Stick und bricht
  erst am Inhalt ab: `code.py: line 11: unknown instruction import`. Eine Datei
  vom Wechseldatentraeger, ohne Kopie.
- Netzlaufwerke sind KEIN Sonderfall: `narwal wsl-mount` hat X: (ein verbundenes
  Netzlaufwerk) eingehaengt, und `narwal build -t x 'X:\'` findet /mnt/x. W:
  scheiterte nur, weil die Freigabe gerade nicht verbunden war (`9p: host is
  down`); die Zeile heisst jetzt "a drive that is not connected stays out".
  Eine erste Fassung behauptete, Netzlaufwerke seien kein drvfs - das war falsch.
- `narwal wsl-mount` ohne Argumente probiert A: bis Z: und nennt, was haengt:
  `C: at /mnt/c`, `D: at /mnt/d`, `X: at /mnt/x`.

Grenze: der Blick ueber \\wsl.localhost ist der Vorab-Test; wenn er selbst
scheitert (Dienst aus), wird trotzdem mount versucht, statt den Befehl zu
verweigern.

## narwal: Version aus dem Tag, und wie rootless die ids mappt (07.12.2026)

Umgebung: WSL2 Alpine, Kernel 6.18.58.1-microsoft-standard-WSL2, als root und
als `nobody` (uid 65534) ueber `su -s /bin/sh nobody -c` (BusyBox-setpriv kennt
kein `--reuid`).

Version, drei Formen, gemessen am gebauten Binary:
- `go build -o /tmp/nb/narwal-dev ./cmd/narwal` -> `narwal version` meldet
  `narwal dev`. Go stempelt in den Arbeitsbaum eine Pseudo-Version
  (`v0.0.0-20261207132125-f7669b30b6f3+dirty`); `internal/version.isRelease`
  nimmt nur `vMAJOR.MINOR.PATCH` an, deshalb bleibt es bei `dev`.
- `go build -ldflags "-X github.com/gurucoyote/narwal/internal/version.Version=v0.1.0"`
  -> `narwal v0.1.0`; `narwal version --format json` fuehrt `v0.1.0` in Client
  und Server.
- `go test ./internal/version/` prueft beides: die Linker-Variable gewinnt,
  ohne sie ist das Ergebnis keine Release-Nummer.

Rootless, eine Box als `nobody` mit Bind-Mount (`NARWAL_ROOT` eine Kopie des
Stores, `chown -R 65534`):
- `narwal run --rm -v /tmp/nb/data1:/data alpine sh -c 'id; touch /data/aus-innen'`:
  innen `uid=0(root) gid=0(root)`, die Datei gehoert aussen `65534:65534` -
  Container-Root ist der aufrufende Nutzer.
- dasselbe gegen ein Verzeichnis `root:root 0755`: `touch: /data/x: Permission
  denied`, Exit 1. Die Box hat genau die Rechte des Aufrufers.
- eine Datei `1234:1234` im Mount erscheint innen als `65534:65534`, lesbar
  bleibt sie ueber die Modusbits.
- als root mit `-u 1000:1000`: innen `uid=1000 gid=1000`, die Datei aussen
  `1000:1000` - dort mappt narwal 0 auf 0 und die genannte id auf sich selbst.
- Vergleich: docker rootless mappt laut docs.docker.com/engine/security/rootless/
  uid-gid-mapping/ ebenfalls Container-0 auf den aufrufenden Nutzer, aber
  zusaetzlich `n` auf `subuid + (n-1)`, also 65.536 ids. narwal mappt eine.
  Deshalb wird `-u/--user` mit einer Nicht-root-id als Nicht-root abgelehnt.

## narwal: Release-Pakete fuer drei Ziele (07.12.2026)

Umgebung: WSL2 Alpine, Kernel 6.18.58.1, als root. Befehl je Ziel:
`./scripts/package-release.sh v0.1.0 linux/amd64|linux/arm64|windows/amd64 /tmp/dist4`.

- linux/amd64: `narwal-v0.1.0-linux-amd64.tar.gz`, 3.551.829 Bytes;
  `file` sagt `ELF 64-bit LSB executable, x86-64`; das Binary im Archiv meldet
  `narwal v0.1.0`.
- linux/arm64: 3.178.585 Bytes; `file` sagt `ARM aarch64`. Auf einem amd64-Host
  laesst sich das nicht ausfuehren, deshalb prueft das Skript stattdessen die
  Build-Infos (`build GOARCH=arm64`).
- windows/amd64: `narwal.exe` 7.022.080 Bytes, davon 4.543.646 Bytes
  eingebettetes Rootfs (die Zeile `rootfs in the binary: ...`); `file` sagt
  `PE32+ executable for MS Windows`; die Build-Infos nennen
  `-tags=narwal_distro`.
- Kein macOS-Paket (Entscheidung Martin, 07.12.2026): Boxen sind
  Linux-Namespaces, auf macOS lief nie eine.

Zwei Fehler, die die Pruefung im Skript gefangen hat, beide vor dem ersten
Release:

- `GOOS`/`GOARCH` wurden nur zugewiesen, nicht exportiert. Das "arm64"- und das
  "windows"-Paket enthielten x86-64-Linux-Binaries; die Paketnamen logen. Jetzt
  `export GOOS GOARCH`, und das Skript vergleicht die Build-Infos mit dem Ziel.
  Rotprobe: dieselbe Datei ohne die Export-Zeile -> Exit 1,
  `package-release: narwal was not built for linux/arm64`.
- Der "laeuft nativ"-Zweig verglich `go env GOARCH`, das den exportierten
  Zielwert zurueckgibt, und fuehrte so das arm64-Binary auf x86-64 aus. Jetzt
  `go env GOHOSTARCH`/`GOHOSTOS`.

## narwal: v0.1.0 ist veroeffentlicht (07.12.2026)

- `gh release view v0.1.0 --json assets` nennt vier Dateien:
  `narwal-v0.1.0-linux-amd64.tar.gz` 3.551.067 Bytes,
  `narwal-v0.1.0-linux-arm64.tar.gz` 3.174.703 Bytes,
  `narwal-v0.1.0-windows-amd64.zip` 5.599.370 Bytes, `SHA256SUMS` 302 Bytes.
- `gh release download v0.1.0` in ein leeres Verzeichnis, dann `sha256sum -c`
  gegen die heruntergeladene `SHA256SUMS`: alle drei `OK`.
- Aus dem Paket entpackt: `./narwal version` -> `narwal v0.1.0`; `--help`
  antwortet.
- Das Windows-Zip enthaelt `narwal.exe` mit 6.998.528 Bytes (Rootfs darin);
  `go version -m` in der CI nennt `-tags=narwal_distro`.
- Gestartet wurde der Lauf mit `gh workflow run release --ref main -f
  version=v0.1.0`, nicht durch das Tag: GitHub Actions hatte seit 19:42 UTC eine
  Stoerung (githubstatus.com: major_outage) und verwarf die Push-Events von main
  und Tag ohne Meldung. Die vier Jobs waren gruen (check 18 s, windows 45 s,
  linux-amd64 31 s, arm64 41 s, publish 9 s).

## narwal: eine fremde uid im Container, gegen docker rootless (07.12.2026)

Umgebung: WSL2 Alpine, Kernel 6.18.58.1, Host-Nutzer `martin` = uid 1000.
Befehl jeweils `narwal run --rm [-u ID] -v DIR:/d alpine sh -c 'id; touch /d/x; ls -ln /d'`.

- Als Host-Nutzer 1000, `-u 4321`: verweigert, Exit 125,
  `narwal: user "4321" needs root on the host: an unprivileged user namespace
  can map one id, not 0 and 4321`. Dasselbe, wenn das Image `USER 4321` traegt:
  die Aufloesung passiert vor dem Start, unabhaengig von `-u`.
- Als root, `-u 4321`, Verzeichnis `4321:4321 0755`: innen `uid=4321 gid=4321`,
  die Datei aussen `-rw-r--r-- 1 4321 4321`.
- Als root, `-u 4321`, Verzeichnis `1000:1000 0777`: aussen ebenfalls
  `4321 4321` - die Datei traegt die id des Prozesses, nicht die des Aufrufers.
- Vergleich, rootless und mit Sub-IDs (podman als Nutzer 1000, `/etc/subuid`
  und `/etc/subgid` fuer die Messung um `martin:200000:65536` ergaenzt und
  danach wieder entfernt): `--user 4321`, `-v` auf ein 0777-Verzeichnis.
  Im Container `uid_map` = `0 1000 1` und `1 200000 65536`; aussen
  `-rw-r--r-- 1 204320 1000`. 204320 = 200000 + (4321-1), genau die Regel aus
  docs.docker.com/engine/security/rootless/uid-gid-mapping/ (0 -> Host-Nutzer,
  n >= 1 -> subuid + (n-1)). Ohne Sub-ID-Eintrag faellt podman auf "single
  mapping" zurueck und kommt nicht ueber das Entpacken des Images hinaus
  (`lchown /etc/shadow: invalid argument`).
- Was daraus folgt: docker rootless legt die Datei mit einer hohen, sonst
  unbenutzten id ab, der Nutzer kommt ohne sudo nicht mehr heran. narwal kennt
  als Nicht-root nur eine id; als root sind die ids echt, also kann eine Datei
  einem lokalen Konto mit derselben Nummer gehoeren.

## narwal: eine Box erbt die Gruppen des Aufrufers nicht mehr (07.12.2026)

Umgebung: WSL2 Alpine, Kernel 6.18.58.1, als root gestartet; die Gruppen von
root enthalten `disk` (6). Vorbereitung je Lauf: `printf geheim >
/tmp/t88/secret; chown 1001:disk /tmp/t88/secret; chmod 0640 /tmp/t88/secret`.
Verglichen wurde das Binary aus v0.1.0 (alt) mit dem Arbeitsstand (neu).

- `run --rm -v /tmp/t88:/m alpine sh -c 'grep ^Groups: /proc/self/status; cat
  /m/secret'`: alt `Groups: 0 0 65534 65534 65534 65534 65534 65534 65534 65534
  65534 65534`, `geheim`, Exit 0. Neu `Groups:` leer, `cat: can't open
  '/m/secret': Permission denied`, Exit 1. Der Fix ist `setgroups(true)` in
  userNamespaceMappings plus `clearSupplementaryGroups` im Kind; nur ein
  root-Host darf das, deshalb bleibt es bei der unprivilegierten Einzel-Map
  aus.
- `-u 1000:disk` auf dasselbe Verzeichnis: `uid=1000 gid=6(disk)
  groups=6(disk)`, `geheim` - wer die Gruppe ausdruecklich verlangt, bekommt
  sie, und die gid steht dann auch in der Map.
- Image mit `USER app` (uid 1000, gid 2000, zusaetzlich in `wheel`=10): alt
  `narwal: init: setgroups: invalid argument`, Exit 125 - die gid 10 fehlte in
  der gidMap. Neu `uid=1000(app) gid=2000 groups=10(wheel),2000`.
- `exec` in eine laufende Root-Box: alt druckte `geheim` und lief in
  `/proc/self/ns/user` = Host-Namespace, also als echter Host-root. Neu
  `Permission denied`, `ns/user` = der Namespace der Box. Der Weg ist
  `nsenter -U`; nur als root, weil das Betreten CAP_SYS_ADMIN im Ziel
  verlangt - ein unprivilegierter Aufrufer bleibt beim alten Aufruf ohne `-U`.
- Aufraeumen: `run --rm -u 4321` als Nutzer 1000 hinterliess alt ein leeres
  `store/boxes/u4321-<pid>` (7 auf 8 Verzeichnisse), neu 7 auf 7; der Fehler
  aus userNamespaceMappings ruft jetzt cleanup().
- Offen, mit dem alten Binary genauso: `exec` in eine rootless gestartete Box
  bricht am ipc-Namespace ab, `nsenter: setns(): can't reassociate to namespace
  'ipc': Operation not permitted`, Exit 1. Nicht von dieser Aenderung, Ticket
  narwal-lv2.

## narwal: --userns keep-id, eine id auf den Aufrufer (07.12.2026)

Umgebung: WSL2 Alpine, Kernel 6.18.58.1. Ein Aufrufer mit uid 1000 soll im
Container als 1212 (oder als `app`, uid 1000) laufen, ohne Sub-IDs.

Drei Formen geprueft, jede mit eigenem kleinen Programm (`/tmp/mapdual`,
`/tmp/nested`), weil `unshare` hier BusyBox ist:

- Nur die gewuenschte id gemappt (`uid_map` = `1212 1000 1`): innen `uid=1212`,
  aber `mount("", "/", MS_REC|MS_PRIVATE)` -> `operation not permitted`, ebenso
  ein tmpfs. Ursache: die Capabilities eines User-Namespace ueberleben ein
  execve nur, wenn der Prozess dort uid 0 ist; narwal re-exect sein Kind, und
  danach ist nichts mehr da, was mounten koennte.
- Zwei Eintraege auf denselben Host-Nutzer (`0 -> 1000` und `1212 -> 1000`):
  `fork/exec: invalid argument`, der Kernel lehnt die Ueberlappung ab.
- Zwei verschachtelte Namespaces: aussen `0 -> 1000` (Init, uid 0, mountet
  `make-private` und tmpfs), innen `101 -> 0` (Programm): innen `uid=101
  gid=101`, Schreiben in den Bind-Mount `ok`, die Datei gehoert aussen 1000,
  mounten innen `operation not permitted`. Genau die gewuenschte Aufteilung.

In narwal umgesetzt als `--userns keep-id`: der aeussere Namespace bleibt, wie
er war, das Programm startet eine Ebene tiefer (`keepIDAttr`).

- `run --userns=keep-id -u 1212 -v /tmp/kid:/d alpine sh -c 'id; touch /d/neu'`
  als uid 1000: innen `uid=1212 gid=1212 groups=1212`, `touch` ok; aussen
  `-rw-r--r-- 1 1000 1000 neu`. Exit 0.
- Image mit `USER app` (uid 1000, gid 2000, Gruppe wheel=10), ohne keep-id:
  Exit 125, `user "app" needs root on the host`. Mit keep-id: `uid=1000(app)
  gid=2000 groups=2000` - die Zusatzgruppe wheel fehlt, weil nur eine gid
  gemappt ist.
- `--userns=keep-id` ohne `-u`: unveraendert `uid=0(root)`, Exit 0.
- `--userns=private`: Exit 2, `--userns "private" is not supported (keep-id)`.
- `exec` in eine keep-id-Box als uid 1000: `narwal exec: setns(mnt): operation
  not permitted`, Exit 1 - derselbe offene Punkt wie bei jeder rootless Box
  (narwal-lv2), nur eine Stufe frueher.

## narwal: exec als normaler Nutzer, und das Arbeitsverzeichnis (07.12.2026)

Umgebung: WSL2 Alpine, Kernel 6.18.58.1, Box von uid 1000 gestartet.

- Alt (v0.1.0): `narwal exec <box> id` als uid 1000 ->
  `nsenter: setns(): can't reassociate to namespace 'ipc': Operation not
  permitted`, Exit 1. Ohne `-U` tritt nsenter dem User-Namespace nicht bei, also
  fehlt das CAP_SYS_ADMIN fuer mnt/ipc/pid.
- `nsenter -t PID -U -m -u -i -p -n` als uid 1000: `nsenter: setgroups:
  Operation not permitted` - busybox will nach dem Beitritt die Gruppen setzen,
  und das verbietet der Namespace.
- `nsenter -t PID -U --preserve-credentials -m -u -i -p -n -- id` als uid 1000:
  `uid=0(root) gid=0(root) groups=0(root)`, Exit 0. Der Kernel laesst einen
  unprivilegierten Nutzer in den User-Namespace, dessen Eigentuemer seine euid
  ist; darin ist er root und kommt an die uebrigen Namespaces.
- Neu: dieselbe Probe mit narwal -> `uid=0(root) gid=0(root) groups=0(root)`,
  Exit 0; eine Box von uid 1000, Schreiben in den Bind-Mount, Datei aussen 1000.
- Arbeitsverzeichnis: busybox-nsenter chdir't VOR dem Beitritt. `-w/tmp` landet
  deshalb im Host-Verzeichnis: `.` hatte die Host-Inode (73730) statt der des
  Box-Verzeichnisses (5394883), und `ls /tmp/hostmark` im Host-Verzeichnis war
  aus dem Prozess nicht sichtbar. Mit `-w/proc/<pid>/root/tmp` stimmt beides
  (Inode 5394883, `pwd` = /tmp). narwal rechnet den Pfad jetzt so um.
- keep-id-Box: exec landet eine Ebene hoeher, also als Box-Root, und sagt es auf
  stderr (`keep-id box: the command runs as the box's root, not as uid 1212`);
  das Programm im inneren Namespace bleibt 1212.

## narwal: v0.1.3, der Tag v0.1.2 fiel dem Windows-Build zum Opfer (08.12.2026)

- `git push` von main und Tag v0.1.2 -> Release-Lauf 47935568451 nach 19 s rot:
  `internal/narwal/user.go:205:3: unknown field Cloneflags in struct literal of
  type syscall.SysProcAttr`, dazu `undefined: syscall.CLONE_NEWUSER`. Der
  Cross-Build `GOOS=windows GOARCH=amd64 go build ./...` im check-Job hat
  `keepIDAttr` in einer Datei ohne Build-Tag gefunden. `go vet ./...` und
  `go test ./...` auf Linux waren gruen - der Fehler war nur auf dem anderen
  Ziel sichtbar. Der Test-Workflow auf main war fuer ea668b6 aus demselben
  Grund rot (15 min 2 s bis zum Abbruch).
- Fix 5c398ea: `keepIDAttr` nach `internal/narwal/user_exec_linux.go`
  (`//go:build linux`), `syscall` aus user.go entfernt. Danach
  `GOOS=windows GOARCH=amd64 go build ./...` und `GOOS=linux GOARCH=arm64 go
  build ./...` gruen, sechs Pakete Tests gruen.
- Neu getaggt als v0.1.3 auf 5c398ea; Release-Lauf 48023322128 gruen, der
  Test-Workflow auf main ebenso (22 s).
- `gh release view v0.1.3 --json assets`: `narwal-v0.1.3-linux-amd64.tar.gz`
  3,55 MB, `narwal-v0.1.3-linux-arm64.tar.gz` 3,18 MB,
  `narwal-v0.1.3-windows-amd64.zip` 5,60 MB, `SHA256SUMS` 302 Bytes.
- `gh release download v0.1.3`, dann `sha256sum -c SHA256SUMS`: drei mal `OK`;
  aus dem Tar entpackt meldet `narwal version` `narwal v0.1.3`, `--format json`
  fuehrt `v0.1.3` bei Client und Server.
- Das Tag v0.1.2 bleibt auf GitHub auf ea668b6 stehen (Release rot, nichts
  paketiert); veroeffentlicht ist v0.1.3.

## narwal: keep-id von selbst, und --userns=fail (08.12.2026)

Umgebung: WSL2 Alpine, Kernel 6.18.58.1, Aufrufer uid 1000.

- `narwal run --rm uapp` (Image mit `USER app`, uid 1000) ohne Flag:
  `narwal run: keep-id: the box runs as uid 1000, the one id this host maps`,
  dann `uid=1000(app) gid=2000 groups=2000`, Exit 0. Bis v0.1.3 war das Exit 125.
- `narwal run --rm -u 1212 alpine sh -c id`: dieselbe Zeile mit 1212,
  `uid=1212 gid=1212 groups=1212`, Exit 0.
- `narwal run --rm --userns=fail uapp id`: `narwal: user "app" needs root on the
  host: an unprivileged user namespace can map one id, not 0 and 1000`, Exit 125
  - die alte Strenge bleibt auf Wunsch.
- `narwal run --rm alpine id`: `uid=0(root)`, keine keep-id-Zeile, Exit 0.
- Als root: `narwal run --rm -u 1212 alpine id` -> `uid=1212 gid=1212`, keine
  Automatik (dort ist die 1:1-Map schon da).
- `narwal exec` in eine automatische keep-id-Box: die keep-id-Zeile beim Start,
  dann `keep-id box: the command runs as the box's root, not as uid 1212`,
  `uid=0(root)`, Exit 0.
- Entscheidung durch `usernsFor` (run.go), Tests in run_test.go (5 Faelle:
  fremde id, Wort des Aufrufers, root, uid 0, Aufloese-Fehler).

## narwal: v0.1.4 veroeffentlicht (08.12.2026)

- Tag v0.1.4 auf d764486, Release-Lauf 48030571399 gruen in 1 min 18; der
  Test-Workflow auf main fuer beide Commits gruen (19 s und 5 min 22 - die
  Warteschlange war voll).
- `gh release view v0.1.4 --json assets`: linux-amd64 3,56 MB, linux-arm64
  3,18 MB, windows-amd64 5,60 MB, `SHA256SUMS` 302 Bytes.
- `gh release download v0.1.4`, `sha256sum -c SHA256SUMS`: drei mal `OK`;
  entpackt meldet das Binary `narwal v0.1.4`.
- Mit dem Artefakt als uid 1000: `run --rm -u 101 alpine sh -c "id; echo geht"`
  -> `keep-id: the box runs as uid 101 ...`, `uid=101 gid=101 groups=101`,
  Exit 0; `run --rm uapp` -> `uid=1000(app) gid=2000 groups=2000`. Die
  Automatik aus narwal-bv0 ist also im Release enthalten.
- Fallstrick: dieselbe Datei unter dem Namen `narwal-014` gestartet ->
  `narwal: unknown command "narwal"`, Exit 2. `exec.go:153` und
  `forward.go:142` erkennen am Basisnamen `narwal`, ob narwal eingebettet
  laeuft; jede Umbenennung kippt das (Ticket narwal-l90).

## narwal: der Namensfallstrick beim Selbst-Re-Exec ist weg (08.12.2026)

- Vorher (v0.1.4): eine Release-Datei als `narwal-014` gestartet brach mit
  `narwal: unknown command "narwal"`, Exit 2. Ursache: `exec.go`,
  `start.go` und `forward.go` lasen `/proc/self/exe` und haengten `narwal` als
  erstes Argument an, sobald der Basisname nicht `narwal` war - die Erkennung
  fuer den eingebetteten Fall, geraten am Dateinamen.
- Neu: `embeddedIn(os.Args)` in narwal.go. Eingebettet heisst genau dann, wenn
  das zweite Wort `narwal` ist - akmesh ruft `narwal.Run` aus
  `Commands["narwal"]` (internal/tools/registry_linux.go:33), sein argv ist
  `akmesh narwal ...`. Acht Faelle in argv_test.go, darunter beide neuen
  Bruchstellen.
- Proben als uid 1000 mit `/tmp/nb2/narwal-014` (Versionsnummer im Dateinamen,
  der Fall der kaputt war): `run --rm alpine sh -c id` -> `uid=0(root)`, Exit 0;
  `--userns=keep-id -u 1212` -> `uid=1212 gid=1212`; `exec` in eine Box ->
  `uid=0(root)`, Exit 0. Ebenso ueber einen Symlink namens `boxrun`.
- Als root mit demselben umbenannten Binary: `run -d --net boxnet -p
  18083:8080` legt `forward-18083.log` an, der Port nimmt Verbindungen an, ein
  `__forward`-Prozess laeuft - also funktioniert auch der dritte Selbst-Re-Exec.

## narwal: v0.1.5 veroeffentlicht, der Namensfall ist am Artefakt geprueft (08.12.2026)

- Tag v0.1.5 auf 7c76845, Release-Lauf 48032975671 gruen; Assets linux-amd64
  3,56 MB, linux-arm64 3,18 MB, windows-amd64 5,60 MB, `SHA256SUMS` 302 Bytes.
- `gh release download v0.1.5`, `sha256sum -c SHA256SUMS`: drei mal `OK`.
- Die entpackte Datei bewusst als `narwal-1.5` kopiert (der Fall, der in v0.1.4
  brach) und als uid 1000 gestartet:
  `./narwal-1.5 version` -> `narwal v0.1.5`;
  `run --rm alpine sh -c "id; echo laeuft"` -> `uid=0(root)`, Exit 0;
  `run --rm --userns=keep-id -u 1212 alpine id` -> `uid=1212 gid=1212`, Exit 0;
  `exec` in eine laufende Box -> `uid=0(root)`, Exit 0.
- Damit ist der Fix nicht nur im Quellbaum, sondern im veroeffentlichten Binary
  geprueft.

## narwal: die Umgebung des Aufrufers war aus der Box lesbar (08.12.2026)

Gefunden über die Upgrade-Zeile von kern 0.62.0, dann bei narwal gemessen.

- Vorher, als uid 1000 mit `GEHEIM=topsecret` in der Umgebung:
  `narwal run --rm alpine sh -c 'tr "\0" "\n" < /proc/1/environ'` gab die
  komplette Umgebung des Aufrufers aus, darunter `CALDAV_PASSWORD` im Klartext.
  Die Umgebung des Programms selbst war sauber (`PATH`, `PWD`, `SHLVL`).
  Leck war PID 1, also narwals eigener Init.
- Nach `initEnv()` (nur `PATH`, `HOME`, `NARWAL_ROOT`, `XDG_CACHE_HOME`,
  `AKMESH_PASTA_DEBUG`): dieselbe Probe zeigt nur `HOME`, `NARWAL_ROOT`, `PATH`.
- `narwal exec` in eine laufende Box: `/proc/1/environ` ebenso nur diese Namen.
- keep-id unverändert (`uid=1212`), sechs Pakete Tests grün,
  `GOOS=windows GOARCH=amd64 go build ./...` grün.
- Zwei Tests in `env_test.go` halten fest, dass kein anderer Name durchkommt.

## narwal: exec als Nutzer der Box, seccomp, signierte Prüfsummen (08.12.2026)

Alle Proben als uid 1000, WSL2 Alpine, Kernel 6.18.

- exec in eine keep-id-Box (`--userns=keep-id -u 1212`): `narwal exec kx id` ->
  `uid=1212 gid=1212 groups=1212`, Exit 0 (vorher 0 mit Warnung). Schreiben:
  `touch /d/von-exec-user` innen 1212:1212, außen 1000:1000.
- `narwal exec -u root kx id` -> `uid=0(root)`, Exit 0; `-u 1212` ebenso 1212.
  Grund: der äußere Namespace mappt 0 auf den Aufrufer, ein anderes id
  (`-u 4321`) bleibt verweigert (Exit 2).
- Normale Box (`alpine`): exec bleibt `uid=0(root)`, wie das Image es sagt.
  Als root mit `-u 1000`: exec `uid=1000`.
- Weg dorthin: nsenter tritt in die Box ein (als ihr Root), narwal kommt über
  `/proc/self/fd/9` mit (sein Pfad existiert in der Box nicht:
  `/proc/self/exe` dort aufzurufen ergab busybox' "applet not found"), die
  Spezifikation reist auf `/proc/self/fd/8`, und das Programm startet eine
  User-Namespace-Ebene tiefer (`keepIDAttr`). Direkt in den inneren Namespace
  zu treten scheitert: `setns(): can't reassociate to namespace 'ipc:
  Operation not permitted'`; `nsenter -S 1212` im äußeren: `setuid: Invalid
  argument`.
- seccomp (Voreinstellung an): `mount -t tmpfs none /mnt/x` in der Box ->
  `mount: permission denied`; `unshare -U true` -> `Operation not permitted`;
  alpine startet weiter (`echo laeuft`, `id`), `apk --version` läuft.
  Mit `--seccomp=off` geht der Mount wieder durch; der Start sagt dabei
  "the box may load kernel modules, trace processes and change namespaces".
  `--seccomp=whatever` -> Exit 2 mit "deny, off".
- Signatur: Schlüsselpaar mit `ssh-keygen -t ed25519 -N ''` erzeugt, öffentlicher
  Schlüssel in `docs/release-allowed-signers` (Identität `narwal-release`),
  privater als Repository-Secret `NARWAL_SIGNING_KEY` gesetzt
  (`gh secret list` zeigt ihn). Probe lokal: `ssh-keygen -Y sign` und
  `ssh-keygen -Y verify` -> "Good narwal signature". minisign wurde verworfen:
  die lokal erzeugten 2.0-Schlüssel kann das minisign 0.12 der Paketquellen
  nicht prüfen.

## narwal v0.2.0: erstes signiertes Release (08.12.2026)

- Tag `v0.2.0` auf `8c05cbf`, Release-Lauf 48052820108: `check` und alle drei
  Builds grün, `publish` **rot**: `Unable to open allowed keys file
  "../docs/release-allowed-signers": No such file or directory` - der
  Publish-Job lädt nur die Artefakte, den Schlüssel hatte er nicht. Behoben
  mit einem Checkout (sparse, nur `docs`) im Publish-Job, Commit `f6d3209`;
  das Tag blieb, der Lauf wurde per `workflow_dispatch -f version=v0.2.0`
  wiederholt (48053137589, grün).
- Artefakte (`gh release download v0.2.0`): amd64 3.560.928 B, arm64
  3.185.767 B, windows 5.608.043 B, `SHA256SUMS` 302 B,
  `SHA256SUMS.sig` 298 B. `sha256sum -c SHA256SUMS` dreimal OK;
  `ssh-keygen -Y verify -f docs/release-allowed-signers -I narwal-release
  -n narwal -s SHA256SUMS.sig < SHA256SUMS` -> `Good "narwal" signature`.
- Das heruntergeladene Binary meldet `narwal v0.2.0`; als uid 1000 läuft eine
  Box (seccomp: `mount: permission denied`, `unshare: Operation not
  permitted`), eine keep-id-Box gibt per `exec` `uid=1212`, mit `-u root` 0.

## narwal api: die Docker-SDK spricht mit narwal (08.12.2026)

Aufbau: `narwal api --listen unix:///tmp/nb2/docker.sock` als uid 1000, eine Box
per CLI gestartet (`run -d --name apibox -l owner=demo -l
com.docker.compose.service=web alpine sh -c "echo from-the-box; sleep 4"`),
dann ein Programm mit `github.com/docker/docker` v26.1.4+incompatible und
`client.FromEnv` plus Versionsaushandlung.

Gemessen:

- `Ping` -> API 1.43, OS linux (der SDK liest den OSType-Kopf von `/_ping`, nicht
  `/version`; der Kopf fehlte zuerst und wurde ergänzt).
- `ServerVersion` -> API 1.43.
- `ImageList` -> 5 Bilder aus dem Store, mit Tags und Größe in MiB.
- `ImagePull("alpine:3.20")` -> `{"status":"pulling ..."}`, dann
  `{"status":"Image is up to date for alpine:3.20"}`; 239 Bytes Strom.
- `ContainerList(All: true)` -> 4 Boxen, apibox mit
  `labels=map[com.docker.compose.service:web owner:demo]`.
- `ContainerLogs` -> `"from-the-box\n"`, also der Rahmen (8 Byte Kopf) korrekt.
- `ContainerInspect` -> name=/apibox status=exited image=alpine mit denselben
  Labels.
- `curl --unix-socket ... /_ping` -> `OK`; der Socket liegt mit `srw-------`.
- `POST /build` -> 404 mit der Liste der angebotenen Pfade.

Nicht gemessen: create/start/wait/kill/stop/rm, events, exec, archive, attach -
das sind die Schritte 2 und 3.

## narwal api: create, start, wait, stop, rm und events (08.12.2026)

Dieselbe Aufstellung wie oben (uid 1000, Store /tmp/nb2/store, Socket unter
/tmp/nb2/docker.sock), Programm mit der Go-SDK v26.1.4. Gemessen:

- `ContainerCreate` mit `Cmd: sh -c "echo aus-der-sdk; sleep 1; exit 3"` ->
  Id, `ContainerStart` 204, `ContainerWait` -> **3** (der Exit-Code kommt an),
  `ContainerLogs` -> `"aus-der-sdk\n"`.
- `ContainerStop` (t=2) auf einer Box mit `sleep 60` -> 204, `ContainerWait` ->
  143, sobald die Box Zeit zum Aufbau hatte (dreimal mit `narwal stop`
  nachgemessen: jedes Mal 143).
- `ContainerRemove` (force) -> beide Boxen weg, Liste danach leer.
- `/events`: `ContainerCreate`/`Start`/`Remove` einer Box `sdkevent` ->
  Aktionen `create`, `start` (die Box endete zwischen zwei Abfragen; der Start
  wird trotzdem gemeldet, damit die Reihenfolge stimmt).
- Ein Stopp wenige Millisekunden nach dem Start lieferte 137 statt 143: die
  Init war mitten im Aufbau, wurde von SIGTERM erwischt und konnte ihren Code
  nicht mehr schreiben. Vorher blieb in genau diesem Fall die Exit-Datei leer
  und `wait` **hing für immer** (erster Lauf, 600 s Timeout). Behoben an der
  Wurzel: die Init setzt ihren Signal-Handler jetzt vor dem Aufbau des Roots,
  und `launch` legt die Exit-Datei vor dem Start an, damit "leer" und "fehlt"
  unterscheidbar sind. `wait` antwortet auf eine nicht laufende Box ohne Code
  mit 137, statt zu warten.

Nicht gebaut: exec, archive, attach (Schritt 3), und Ports/Netz über die API -
`NetworkMode` ungleich `none` wird mit Grund abgelehnt.

## narwal api: exec, attach, archive, und das docker-CLI selbst (08.12.2026)

Erst die Go-SDK v26.1.4 (uid 1000, Store /tmp/nb2/store, Socket
/tmp/nb2/docker.sock), Programm `cmd/ex`:

- `ContainerExecCreate`/`ContainerExecAttach` mit `sh -c "echo aus-dem-exec; exit 5"`
  -> Ausgabe `"aus-dem-exec\n"`, `ContainerExecInspect` ExitCode **5**.
- `exec cat` mit `AttachStdin`: `hallo aus stdin` kam im Programm an.
- `CopyToContainer` (tar mit x.txt nach /tmp) -> `cat /tmp/x.txt` gibt
  `von draussen`; `CopyFromContainer` liefert denselben Inhalt, Mode 644, und
  den Stat-Kopf mit dem Namen x.txt.
- `ContainerAttach` -> `startzeile`, also der Logstrom im Rahmenformat.

Dann das statische docker-CLI 27.3.1 (`download.docker.com`, linux/x86_64) mit
`DOCKER_HOST=unix:///tmp/nb2/docker.sock`:

- `docker run --rm alpine sh -c 'echo vorne; exit 4'` -> Ausgabe `vorne`,
  Exit-Code **4**.
- `docker run -d`, `docker ps`, `docker logs`, `docker exec` (Exit 9),
  `docker cp` hinein und heraus, `docker kill` (danach `docker wait` -> **137**),
  `docker rm` - alle grün.

Drei Fehler, die erst der echte Client zeigte:

1. `/wait` schickte die Kopfzeilen erst mit dem Body. Der Client blockiert in
   `Do()` bis dahin, also hing `docker run` zwischen create und start. Jetzt
   gehen die Kopfzeilen sofort raus, der Body beim Ende.
2. `/attach` verweigerte eine Box im Zustand "created" mit 409. Die CLI hängt
   sich aber *vor* dem Start an. Jetzt wird erst umgeschaltet (101) und dann auf
   den Start gewartet.
3. `docker run` schickt `NetworkMode: "default"`. Die Annahme, nur `""` und
   `"none"` seien harmlos, war falsch: `default` heißt "was dieser Daemon tut",
   und das ist bei narwal kein Netz. `default` wird angenommen, `bridge` und
   alles andere weiter mit Grund abgelehnt.

Nicht gebaut (eigener Ticket-Vorschlag): Netz und Ports über die API
(`NetworkMode: bridge`, `PortBindings`), weil eine Box dafür eine Adresse,
einen veth und veröffentlichte Ports braucht.

## narwal api: Netz und Ports (08.12.2026)

Root, eigener Store /tmp/nb3 (der alte Store /tmp/nb2 gehoert uid 1000; als root
scheitert dort `mkdir mnt/dev/pts` mit "permission denied", weil ein Image, das
ein anderer Nutzer gepullt hat, im Userns nur 65534 ist - kein API-Fehler,
sondern ein Store mit gemischten Eigentuemern).

- `narwal net-init --net narwal0 --egress` -> `network narwal0 ready: bridge
  nwnarwal0, gateway 10.44.0.1`.
- `docker run -d --name web -p 8080:80 alpine sh -c 'while true; do printf
  "HTTP/1.0 200 OK\r\n\r\nhallo-vom-netz\n" | nc -l -p 80; done'`
  -> `curl -s http://127.0.0.1:8080/` gibt `hallo-vom-netz`.
- `docker port web` -> `80/tcp -> 0.0.0.0:8080`.
- `docker inspect -f '{{.HostConfig.NetworkMode}} ip={{.NetworkSettings.IPAddress}}' web`
  -> `bridge ip=10.44.0.2`.
- `docker ps --format '{{.Names}}|{{.Status}}|{{.Ports}}'` -> `web|Up 2s|80/tcp`.
- `docker run --rm --network bridge alpine sh -c 'printf "GET / HTTP/1.0\r\n\r\n" | nc -w 3 10.44.0.2 80'`
  -> `HTTP/1.0 200 OK` und `hallo-vom-netz` (Box zu Box ueber die Bridge).
- `docker network ls` -> `eb1fa6d77c9e bridge bridge local`;
  `docker network inspect bridge -f '{{.Name}} {{range .IPAM.Config}}{{.Subnet}} gw {{.Gateway}}{{end}}'`
  -> `bridge 10.44.0.0/16 gw 10.44.0.1`.
- `docker network create foo` -> abgelehnt: "narwal does not create networks
  through the API: ... made once with \"narwal net-init --net NAME\"".
- Nach `docker rm -f web` steht `"boxes": {}` im Netz-JSON: die Adresse ist
  zurueck.

Ohne Port bleibt `NetworkMode: "default"` ein Leben ohne Netz (gemessen: eine
Box ohne `-p` und ohne `--network` erreicht 10.44.0.2 nicht); mit `-p` schickt
die CLI "default" plus PortBindings, und genau dann landet die Box auf der
Bridge.

## testcontainers-go gegen narwal (08.12.2026)

Programm `tcdemo` (testcontainers-go v0.34.0, `TESTCONTAINERS_RYUK_DISABLED=true`,
root, Store /tmp/nb3, Netz 10.44.0.0/16). Ein Container mit `ExposedPorts:
["8080/tcp"]`, warten auf den Port, exec, Datei kopieren, Logs, beenden:

    1 start ok
    2 id: 9a99612a57d8
    3 mapped port: 44835
    4 host: localhost
    5 exec exit=7 ausgabe="aus-dem-exec"
    6 copy hinein ok, inhalt="hallo von der Platte"
    7a port antwortet: "tc-antwort"
    7 logs: ""
    8 terminate ok

Drei Fehler, die erst testcontainers zeigte - alle behoben:

1. `ExposedPorts` ohne Host-Port: testcontainers schickt `PortBindings` mit
   leerem `HostPort`, das heißt bei docker "nimm einen freien". narwal lehnte
   ab. Jetzt wird daraus `0:BOX`; `launch` waehlt den Port vor dem Start, legt
   ihn in `spec.json` ab, und `docker port`/inspect lesen ihn dort (44835).
2. `ImageInspect.Size` war ein Text ("4 MB") - docker liefert Bytes, und die
   SDK bricht mit "cannot unmarshal string into Go struct field ImageInspect.Size
   of type int64" ab. Jetzt Bytes, plus VirtualSize.
3. `docker cp` im Werkzeug geht als *gzip*-Tar hinaus: ein 128-Byte-Body, den
   der tar-Leser als "unexpected EOF" beendet. `PUT /archive` erkennt die
   gzip-Magic und entpackt vor dem Lesen.

Dazu ein Fehler in narwal, der ohne testcontainers nie aufgefallen waere: der
`filters`-Parameter von `/containers/json` wurde als `map[string][]string`
gelesen. Die CLI schickt diese Form, eine SDK die Form `{"label":{"k=v":true}}`.
Beide Formen werden jetzt gelesen, und ein `name`-Filter wirkt ebenfalls -
vorher kam jeder Filter leer zurueck und die Liste enthielt jede Box.

Ryuk (der Aufraeumer von testcontainers) laeuft nicht durch: der Container
startet, kann aber nicht mit dem Socket im Box-`/var/run/docker.sock`
sprechen ("new reaper: ping: Cannot connect to the Docker daemon at
unix:///var/run/docker.sock"), auch wenn der Socket dort sichtbar ist
(`srw------- root root`) und der Server laeuft. Mit
`TESTCONTAINERS_RYUK_DISABLED=true` laeuft der ganze Ablauf; Ryuk ist ein
eigenes Ticket.

## Der Reaper laeuft: drei Fehler, die testcontainers aufgedeckt hat (08.12.2026)

Gemessen mit `/tmp/nb3/tcdemo` (testcontainers-go v0.34.0) ueber
`narwal api --listen unix:///tmp/nb3/docker.sock`, **ohne**
`TESTCONTAINERS_RYUK_DISABLED`: alle acht Schritte gruen, der Reaper-Container
`testcontainers/ryuk:0.10.2` startet, lauscht auf `:8080` und raeumt am Ende auf.
Vorher brach der Lauf an drei Stellen ab, und keine davon war Ryuks Schuld:

1. **Das Mount-Ziel folgte dem Host.** Das Ryuk-Image traegt `/var/run` als
   absoluten Symlink auf `/run`. narwal setzte den Bind als Text an den
   Box-Baum und loeste dabei auf dem Host auf: es legte `/run/docker.sock` auf
   dem Host an (nachgemessen, die Datei lag dort als root) und band dorthin.
   In der Box war der Socket dann nicht vorhanden. Jetzt wird das Ziel so
   aufgeloest, wie die Box es sieht - absolute Symlinks im Box-Baum verwurzelt,
   wie mobys `FollowSymlinkInScope` ("/foo/bar -> /outside" wird zu
   "/foo/outside"), Klettern ueber die Wurzel und Schleifen sind Fehler. Bauen
   und Kopieren behalten ihre strenge Regel; nur das Mount-Ziel folgt.
2. **Der Hostname war zu lang.** testcontainers nennt seinen Reaper
   `reaper_<64 Hexzeichen>`; narwal setzte den Box-Namen als Hostname, der Kern
   nimmt 63 Bytes, `sethostname` scheiterte mit EINVAL und die Box starb im Init
   mit Exit 125 ("set hostname: invalid argument"). Jetzt wird der Name
   passend gemacht (Zeichen erlaubt, auf 63 gekuerzt).
3. **"Started" hiess noch nicht "der Port antwortet".** Der Forwarder wird als
   Kind gestartet und braucht einen Moment bis `listen`. testcontainers prueft
   den veroeffentlichten Port sofort, mit einer Wiederholung; es sah einen
   abgelehnten Port und erklaerte die Box fuer kaputt. Jetzt wartet `narwal run
   -p` nach dem Start des Forwarders, bis der Port eine Verbindung annimmt
   (hoechstens 3 s, danach ein Fehler mit Grund).

Wiederholt mit testcontainers-go v0.45.0 (Reaper `testcontainers/ryuk:0.14.0`):
ebenfalls acht von acht Schritten gruen, ohne `TESTCONTAINERS_RYUK_DISABLED`. Die
Version der Demo war keine Grenze, sondern nur der Stand, mit dem sie gebaut war.

Was als Naechstes wie ein Loganzeigefehler aussah, war keiner: `docker logs`
kam im Schritt 7 leer zurueck. Gemessen mit einer Box, die `echo zeile1` laeuft,
liefert `/containers/{id}/logs` den Text als Rahmen, sobald die Box ihn
geschrieben hat - sofort nach dem Start ist die Antwort korrekt leer. Das
Demo-Image schrieb nichts: busybox' `nc -l` gibt die empfangene Anfrage nicht auf
stdout aus, die Zeile `GET / HTTP/1.1` aus dem frueheren Lauf kam aus einer
anderen Fassung des Befehls. Mit einer Marke im Befehl (`echo bereit`) steht
`7 logs: "bereit\n"` - der Endpunkt ist in Ordnung.

## Healthcheck: die Schleife im Box-Init (09.12.2026)

Gemessen am Binary aus dem Arbeitsbaum (root, alpine:3.20 aus dem Store), Healthcheck ueber `--health-cmd`, Status in `<store>/boxes/<name>/health.json`.

    $ narwal run -d --name hcbox --health-cmd "test -f /bereit" \
        --health-interval 1s --health-retries 2 alpine:3.20 sleep 60
    hcbox
    $ sleep 1;  cat ~/.cache/narwal/boxes/hcbox/health.json
    {"status":"starting","failing_streak":1,"log":[...]}
    $ sleep 3;  cat ...
    {"status":"unhealthy","failing_streak":4,"log":[...]}
    $ narwal exec hcbox /bin/touch /bereit; sleep 2; cat ...
    healthy 0
    $ narwal exec hcbox /bin/rm /bereit; sleep 2.5; cat ...
    unhealthy 3

Startperiod, Timeout und Neustart:

    $ narwal run -d --name hcstart --health-cmd "false" --health-interval 500ms \
        --health-start-period 3s --health-retries 1 alpine:3.20 sleep 30
    in StartPeriod (t+2s): starting 4      (vier Fehlschlaege, Status bleibt starting)
    nach StartPeriod (t+4,5s): unhealthy 9

    $ narwal run -d --name hctime --health-cmd "sleep 30" --health-timeout 1s \
        --health-interval 3s alpine:3.20 sleep 30
    t+4s: log[-1] = exit 124, "healthcheck timed out after 1s"

    $ narwal stop hcbox        -> health.json bleibt mit letztem Stand (wie docker)
    $ narwal start hcbox       -> starting 1

Der Status bleibt nach `stop` stehen, weil docker ihn auch stehen laesst (`docker ps -a` zeigt "(healthy)"); `rm` entfernt den Box-Ordner samt Datei, und `start` beginnt bei `starting`. Gegenprobe ohne Healthcheck: `narwal run -d alpine:3.20 sleep 5` legt keine health.json an, und ein Timing-Flag ohne Check wird mit Exit 2 abgelehnt.

## Healthcheck: ps, inspect und die API (09.12.2026)

    $ narwal run -d --name hcv --health-cmd "test -f /bereit" \
        --health-interval 500ms --health-retries 2 alpine:3.20 sleep 60
    $ narwal ps
    ...  Up 2s (unhealthy)  hcv
    $ narwal inspect hcv | jq '.State.Health'
    {"Status": "unhealthy", "FailingStreak": 4, "Log": [{"Start": "...", "End": "...", "ExitCode": 1, "Output": ""}, ...]}

Gegen den Socket (`narwal api --listen unix://...`, curl):

    GET /containers/json   -> Status "Up 18s (unhealthy)", State "running"
    GET /containers/{id}/json -> State.Health: unhealthy, FailingStreak 37, Log 5 Eintraege (Deckel greift)

Das Log bleibt bei fuenf Eintraegen, obwohl 37 Proben fehlschlugen. `ps --format json` traegt zusaetzlich ein Feld `Health` mit `Status` und `FailingStreak`; eine Box ohne Healthcheck hat weder den Zusatz noch das Feld (`Health` fehlt im JSON, nicht null).

## compose liest den Box-Status statt eigener Proben (09.12.2026)

Stack in einem Scratch-Ordner: `db` (alpine:3.20, Kommando `sleep 2; touch /bereit; sleep 60`, healthcheck `test -f /bereit`, interval 500ms, retries 2) und `web` mit `depends_on: db: condition: service_healthy`.

Ohne start_period, wie erwartet:

    $ narwal compose up -d
    Started db (db)
    narwal compose: service "db": db is unhealthy (its healthcheck keeps failing; ...)

Mit `start_period: 3s`:

    $ time narwal compose up -d
    Started db (db)
    Started web (web)
    real 0m2,688s        (up wartete, bis db healthy war, dann erst web)

    $ narwal compose ps --format=json
    db running 'healthy'; web running ''

    $ narwal exec db /bin/rm /bereit; sleep 1.5; composer ps ...
    db running unhealthy          (compose hat nicht selbst geprobt, es liest health.json)
    $ narwal exec db /bin/touch /bereit; sleep 1
    db healthy

`healthcheck: disable: true`: Box ohne health.json, `compose ps --format=json` zeigt `Health: ""`. Der Zusatz aus dem ersten Zeitraum (4 Proben a 200 ms) ist entfallen; die Zeit vom Start bis healthy kommt jetzt aus der Taktung der Box und `start_period`.

## ps --filter health= und status= (09.12.2026)

Vorher wurde jeder Filterwert ohne `label=` als Labelname gelesen, also antwortete `--filter health=unhealthy` leer mit rc=0. Jetzt:

    $ narwal ps --filter health=unhealthy
    06fd90e06046   alpine:3.20   sleep 30   1s   Up 1s (unhealthy)   hcf

    $ narwal ps -a --filter status=exited | head -3
    e79bbccbcbc9   alpine      /lait tool list   Exited   Exited (0) 4h0m56s ago   alpine-1514362

    $ narwal ps --filter health=kaputt
    narwal ps: --filter health= wants healthy, unhealthy, starting or none, not "kaputt"   (rc=2)
    $ narwal ps --filter foo=bar
    narwal ps: --filter "foo" is not supported; narwal ps knows label=, health= and status=   (rc=2)

Ueber den Socket (`GET /containers/json?filters=...`):

    {"health":["unhealthy"]}                        -> 1 Box, /hcf, "Up 6s (unhealthy)"
    {"health":["none"],"status":["running"]}        -> 2 Boxen (die debian-Boxen ohne Check)

`health=none` trifft nur Boxen ohne Datei; Werte, die narwal nie erzeugt (paused, restarting, dead), sind erlaubt und liefern nichts.

## health_status im Event-Strom (09.12.2026)

    $ narwal api --listen unix:///tmp/narwal.sock &
    $ curl -sN --unix-socket /tmp/narwal.sock 'http://x/events?filters=%7B%22event%22%3A%5B%22health_status%22%5D%7D'
    $ narwal run -d --name hev --health-cmd "test -f /bereit" \
        --health-interval 300ms --health-retries 1 alpine:3.20 sleep 60
    $ narwal exec hev /bin/touch /bereit        (nach 1,2 s)
    $ narwal exec hev /bin/rm /bereit

Der Strom liefert, in dieser Reihenfolge:

    health_status: starting   | hev
    health_status: unhealthy  | hev
    health_status: healthy    | hev
    health_status: unhealthy  | hev

Mit Filter erscheinen nur diese Zeilen (kein create/start dazwischen), ohne Filter kommen create und start vorweg. Beim Verbinden wird der Stand bestehender Boxen nicht nachgereicht - erst der naechste Wechsel; eine zwischen zwei Polls gestartete Box meldet ihren ersten Stand. Eine Box ohne health.json erzeugt keine health_status-Zeile (Test healthFlips).

## PTY: run -t in der Box (10.12.2026)

Der Aufrufer hatte ein echtes Terminal (pty.fork aus Python), die Box lief mit
`alpine:3.20`. Commands und Ausgaben:

    python3 - <<'PY'  # pty.fork, dann os.execv("./bin/narwal", [... "-t" ...])
    narwal run --name pty4 -t alpine:3.20 sh

Erste Fassung mit dem pty auf dem Host: `test -t 0` sagte ja, `test -t 1` ja,
`echo hi > /dev/tty` ging, aber `tty` sagte "not a tty" und `ls /dev/pts` fand
nichts. Ursache: der tmpfs auf /dev deckt das Verzeichnis dev/pts zu, der
devpts-Mount lief deshalb ins Leere (`/dev/pts not mounted` blieb stumm, weil
der Fehler verworfen wurde). Ein pty vom Host ist ausserdem ein Knoten der
Host-Instanz und in der Box nicht sichtbar.

Zweite Fassung, pty in der Box geoeffnet, Init reicht es ueber die Rohre durch:

    stdin-tty
    stdout-tty
    /dev/pts/0
    0     ptmx
    hi
    ctty-ok
    24 80

    # Eingabe ueber das Terminal
    echo hallo-aus-der-box  ->  hallo-aus-der-box

    # Groesse folgt dem Aufrufer
    stty size  ->  30 100   (pty auf 30x100 gesetzt)
    stty size  ->  45 140   (danach auf 45x140 gesetzt, ohne Neustart)

    # Strg-C
    sleep 30, dann 0x03  ->  ^C, Shell-Prompt zurueck, narwal lief weiter;
    echo noch-da  ->  noch-da

    # Sitzung im Log
    narwal logs pty4  ->  "30 100\r\n/ # echo hallo-aus-der-box\r\n..."

    # Gegenproben
    narwal run --name ptyx -d -t alpine:3.20 sh -c true
      -> narwal run: -d with -t is not supported: a detached box has no one to
         read its terminal. Use -t in the foreground, or -d without -t   rc=2
    narwal run -t alpine:3.20 sh -c true </dev/null
      -> narwal run: -t needs a terminal on stdin: the input device is not a
         TTY   rc=1
    narwal run --name pty6 alpine:3.20 sh -c 'test -t 0 || echo stdin-pipe-ok'
      -> stdin-pipe-ok   rc=0   (ohne -t unveraendert)

## PTY: exec -t in einer laufenden Box (10.12.2026)

    narwal run --name exbox -d alpine:3.20 sleep 3600
    # dann aus einem echten Terminal (pty.fork):
    narwal exec -t exbox sh

    test -t 0        -> stdin-tty
    tty              -> /dev/pts/0
    ls /dev/pts      -> "0  ptmx"
    stty size        -> 28 96    (Terminal vorher auf 28x96 gesetzt)
    # danach auf 42x150 gezogen
    stty size        -> 42 150    (ohne Neustart)
    sleep 30, 0x03   -> ^C, Prompt zurueck, echo noch-da -> noch-da
    exit             -> rc 0

    # Gegenproben
    narwal exec exbox sh -c 'echo normal-ok; test -t 0 || echo kein-tty'
      -> normal-ok / kein-tty    rc=0   (ohne -t unveraendert)
    narwal exec -t exbox true </dev/null
      -> narwal exec: -t needs a terminal on stdin: the input device is not a
         TTY   rc=1
    narwal exec -i exbox sh -c 'echo i-ok'  -> i-ok   rc=0

Weg: mit -t laeuft der Befehl unter narwal selbst in der Box (der nsenter-Pfad
kann nicht relayen, weil er den Prozess ersetzt). Der Helfer oeffnet das pty in
der Box, gibt dem Programm den Slave mit Setsid/Setctty und reicht den Master
ueber seine stdio durch; Groessen kommen wie bei run ueber fd 3.

Ein Fehler auf dem Weg, der ohne -t nie auftrat: die Spec-Pipe landete von selbst
auf fd 8, und der Dup2 auf denselben Deskriptor antwortet EINVAL (dup3). Die
Uebergabe prueft jetzt, ob der Deskriptor schon auf der Zielnummer sitzt, und
laesst ihn sonst dort.

## PTY: exec mit Tty ueber die Docker-API (10.12.2026)

Server: `narwal api --listen unix://.../api.sock`, Box `apibox` (alpine, detached),
Client von Hand (socket, HTTP/1.1, gehijackte Verbindung).

    POST /containers/apibox/exec  {"Cmd":["sh","-c","test -t 0 && echo stdin-tty; tty; stty size; echo fertig"],
                                   "Tty":true,"AttachStdout":true}
      -> 201 Created

    POST /exec/<id>/start  {"Tty":true,"ConsoleSize":[33,111]}
      -> 101 UPGRADED, danach roh:
         stdin-tty
         /dev/pts/0
         33 111
         fertig
      kein Rahmenkopf am Anfang (Byte 1 statt 0x01)

    # Gegenprobe ohne Tty
    POST /exec/<id2>/start {}   -> erster Frame-Kopf 01 00 00 00 00 00 00 09

    # Refusals
    POST /containers/create {"Tty":true,...}
      -> 400 "a box started through the API runs detached, so a TTY would have no
         reader. Start it with \"narwal run -t\" for a terminal; attaching one to
         a running box is not implemented yet"
    POST /exec/<ohne-tty>/start {"Tty":true}   -> 400 "this exec was created
         without a Tty ..."

## compose: tty und stdin_open (10.12.2026)

    services: {web: {image: alpine:3.20, command: ["sleep","60"], tty: true}}
    narwal compose ... up -d
      -> narwal compose: service "web": tty: true needs an attached terminal,
         and compose starts services detached - a terminal nobody reads stalls
         the program. Use "narwal run -t" for an interactive box; attaching a
         terminal to a running box is not implemented yet   rc=1

    services: {stdopen: {image: alpine:3.20, stdin_open: true, tty: false,
               command: ["sh","-c","test -t 0 || echo stdin-ist-null; sleep 60"]}}
    narwal compose ... up -d   -> Started stdopen (stdopen)   rc=0
    narwal compose ... logs    -> stdin-ist-null

Fallstrick auf dem Weg: der Vorab-Blick mit `*yaml.Node` kann einen Skalar nicht
aufnehmen ("cannot unmarshal !!bool `true` into yaml.Node"); der Fehler wurde
verschluckt und die Pruefung lief nie. Die tty-Ablehnung sitzt jetzt nach dem
Decode im typisierten Struct (TestComposeRefusesTty).

## Windows: -t kommt durch wsl.exe (10.12.2026)

Gebaut: `GOOS=windows GOARCH=amd64 go build -o narwal.exe ./cmd/narwal`, in einer
echten Konsole gestartet (`cmd /c start /wait run.bat`), `AKMESH_WSL_DISTRO=alpine`
(dort liegt kein /bin/narwal, die Weiterreichung ist trotzdem sichtbar).

    narwal.exe exec -t box sh            (Konsole auf stdin)
      -> narwal: alpine has no /bin/narwal; it is not the narwal distribution
         exit=1        (erreicht WSL, keine Ablehnung mehr)

    echo x | narwal.exe exec -t box sh
      -> narwal: -t needs a terminal on stdin: the input device is not a TTY
         exit=1

    narwal.exe exec box sh               (ohne -t)
      -> dieselbe WSL-Meldung, exit=1

    narwal.exe exec -t box sh < nul      (NUL ist ein Zeichengeraet)
      -> dieselbe WSL-Meldung, exit=1    (interactive() sagt ja, wie auf Linux)

Der Transport selbst war am 09.12.2026 gemessen (Probe mit denselben Argumenten:
Konsolen-Handles durchgereicht -> test -t 0 ja, test -t 1 ja, /dev/tty offen;
Rohre -> nein). Zusammen: ohne decodeWriter erreicht die Konsole wsl.exe, und
wsl.exe gibt der Distribution ein Terminal.

UNGEMESSEN: der ganze Weg mit einer registrierten narwal-Distribution
(`narwal wsl-init` legt sie an - ein Registrierungseintrag und eine Platte auf
dem Windows-Host, deshalb nicht ohne Freigabe gemacht). Bis dahin sagt wslrun
ehrlich, dass die Distribution fehlt.

## attach: ein Terminal an eine laufende Box (10.12.2026)

Boxen: `narwal run -d -t --name m1 alpine:3.20 sh -c 'exec sh'`, Bedienung ueber
ein echtes Terminal (python `pty.fork`, TIOCSWINSZ).

    narwal attach m1
      -> Prompt da, "stty size" 30 100, nach Resize 44 132 ohne Neustart
      -> Tippen kommt an, Strg-C toetet nur das sleep, die Box lebt
    Strg-P Strg-Q
      -> "read escape sequence", Exit 1, Box laeuft weiter
    narwal logs m1
      -> die ganze Sitzung steht im Log

    zwei Anhaenger gleichzeitig
      -> A tippt "echo von-A", B tippt "echo von-B": beide sehen beides
    attach auf eine Box mit `sh -c 'sleep 2; exit 7'`
      -> attach endet mit 7
    narwal stop m1
      -> console.sock ist danach weg (vorher vorhanden)

Ablehnungen (gemessen):
    attach auf eine gestoppte Box   -> "is not running: start it first", Exit 1
    attach auf eine Box ohne -t     -> "has no terminal: ... its output is already
                                       in narwal logs nt1", Exit 1
    attach auf eine Box, die im Vordergrund mit -t laeuft
                                    -> "has a terminal, but the narwal that started
                                       it holds it", Exit 1
    attach ohne Namen               -> "name a box", Exit 2
    attach mit Pipe auf stdin       -> "the input device is not a TTY", Exit 1

## attach ohne Terminal: -d -i (10.12.2026)

Boxen ohne pty, stdin bleibt offen (`run -d -i`), Anhaenger ueber ein echtes
Terminal (python pty.fork). Die Box schreibt weiter ins Log; attach liest ab der
Endposition mit.

    narwal run -d -i --name si1 alpine:3.20 sh -c 'while read l; do echo "hat:$l"; done'
    narwal attach si1
      -> "hallo-box" getippt  ->  "hat:hallo-box" erscheint sofort
      -> "zweite"             ->  "hat:zweite"
      -> Strg-P Strg-Q        ->  "read escape sequence", Exit 1, Box laeuft weiter
    narwal logs si1           -> hat:hallo-box, hat:zweite

    Box `sh -c 'read l; exit 5'`, attach, eine Zeile ->
      attach endet mit Exit 5 (der Code der Box)

    compose-Dienst mit stdin_open: true, attach compi, "zeile" ->
      "got:zeile" im Terminal und im Log

Nebenbefund, gemessen: im Kochmodus frisst die Zeilenregel ^Q (IXON), das
Abloese-Paar kommt dort nie an. Deshalb schaltet der Anhaenger auf cbreak
(-ICANON, -IXON): jedes Byte geht sofort durch, das Terminal echot weiter (die
Box hat ja kein pty, das echon koennte), und Strg-P Strg-Q funktioniert.
Voller Rohmodus waere falsch: der Anhaenger tippte blind.

## compose: tty: true (10.12.2026)

    services:
      ct:
        image: alpine:3.20
        tty: true
        command: ["sh", "-c", "exec sh"]

    narwal compose -f ... up -d        -> Started ct (ct)
    narwal attach ct                   -> Prompt / #
    stty size                          -> 28 92
    Resize auf 44x133, stty size       -> 44 133
    Strg-P Strg-Q                      -> "read escape sequence", Exit 1
    narwal ps / compose ps             -> Up / running (der Dienst laeuft weiter)
    narwal logs ct                     -> die ganze Sitzung

Ohne `stdin_open` daneben, weil ein Terminal den stdin mitbringt (`Stdin:
StdinOpen || Tty`).

## Windows von Ende zu Ende: run -t, attach, exec -t (10.12.2026)

Auf dem Windows-Host angelegt (mit Freigabe, das ist der einzige Schritt, der dort
Zustand anlegt): `narwal.exe wsl-init --name narwal --tar narwal-wsl.tgz` -> "narwal
is ready", `wsl -l -v` zeigt `narwal Stopped 2`, `/bin/narwal version` sagt
`narwal dev`. Image im Store: `wsl -d narwal -u root --exec /bin/narwal pull
alpine:3.20` -> 7,8 MB (narwal laeuft dort als root, weil Boxen root brauchen).

Gemessen, jedes Mal in einer echten Windows-Konsole (`cmd /c start /wait`, Ausgabe
in eine Datei; stdin bleibt die Konsole, damit -t die ehrliche Bedingung prueft):

    narwal.exe run -t --name w1 alpine:3.20 sh -c "test -t 0 && echo stdin-tty; \
      test -t 1 && echo stdout-tty; tty; stty size; echo fertig"
      -> stdin-tty / stdout-tty / /dev/pts/0 / 37 133 / fertig, exit 0

    narwal.exe run -d -t --name w2 alpine:3.20 sh -c "exec sh"    -> w2, exit 0
    narwal.exe ps                                                 -> w2 Up

    echo x | narwal.exe attach w2
      -> "narwal: -t needs a terminal on stdin: the input device is not a TTY", exit 1

    narwal.exe attach w2 in einem Konsolenfenster, Tasten per AppActivate+SendKeys:
      "stty size"                -> 37 133
      "echo hallo-von-windows"   -> hallo-von-windows
      Strg-P Strg-Q              -> attach exit 1, Box laeuft weiter
      narwal logs w2             -> / # stty size / 37 133 / echo hallo-von-windows

    narwal.exe exec -t w2 sh -c "test -t 0 && echo stdin-tty; tty; stty size"
      -> stdin-tty / /dev/pts/1 / 37 133, exit 0

Damit ist die Kette geschlossen: die Windows-Konsole erreicht wsl.exe unveraendert
(decodeWriter ist bei -t aus), wsl.exe gibt der Distribution ein Terminal, das
Linux-narwal oeffnet das pty in der Box, und die Groesse (37x133) ist die des
Windows-Fensters, nicht ein Standardwert.
