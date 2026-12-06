# Planner-Prüfbericht narwal, 06.12.2026

Ein Planner-Lauf (Profil planner, freigegeben für go build, go vet und go test) hat den
Arbeitsbaum auf Alltagstauglichkeit, Fallstricke, Bugs und Sicherheitslücken geprüft.
Kein Code geändert; der Bericht ist die Grundlage der Tickets, die er unten nennt.

Gelesen, nicht ausgeführt: Kernel-Wirkung (Mount-Flags, Overlay, pasta als Nicht-root) ist aus
dem Code abgeleitet. Nicht gelesen: docs/measurements.md, die Testdateien, der CI-Workflow, .beads.

## Zuordnung Befund zu Ticket

- Befund 1: narwal-f5k (P1) Entpacken: Symlink-Ausbruch aus dem Rootfs (extract, load, cp)
- Befund 2: narwal-pbb (P1) -v :ro ist für Verzeichnisse wirkungslos
- Befund 3: narwal-nh9 (P1) Box-Start und build folgen Symlinks im Image
- Befund 4: narwal-u92 (P1) exec ohne nsenter bleibt im Host-Netz
- Befund 5: narwal-7ny (P2) USER wird in Image, Dockerfile und compose ignoriert
- Befund 6: narwal-9f1 (P2) compose: alle Dienste im ersten Netz, external-Netze werden gelöscht
- Befund 7: narwal-ue7 (P2) -d-Boxen geben IP und veth nach eigenem Ende nie frei
- Befund 8: narwal-46o (P2) stop/rm können bei PID-Wiederverwendung fremde Prozesse beenden
- Befund 9: narwal-s68 (P2) Fehlerpfade zerstören Images oder hinterlassen unlöschbare Reste
- Befund 10: narwal-az0 (P2) Namen mit ../ legen Verzeichnisse außerhalb des Stores an
- Befund 11: narwal-ixs (P3) compose ps --format=json bricht an Healthcheck-Ausgaben
- Befund 12: narwal-un1 (P3) Getaggte Images scheitern in build, compose, cp und rmi
- Befund 13: narwal-7ue (P3) Unterbefehle: kein --help, unbekannte Flags mit Exit 0
- Befund 14: narwal-p9m (P3) TLS-Downgrade zu breit, build --net boxnet unverdrahtet

---

## Alltagstauglichkeit von narwal - Prüfbericht und Empfehlungen

Stand: 06.12.2026. Geprüft am aktuellen Arbeitsbaum von `/root/narwal`
(`go test ./...`: `ok github.com/gurucoyote/narwal/internal/narwal 0.298s`;
`go vet ./...` und `gofmt -l .`: ohne Befund).

## 1. Kurzfassung

Für vertrauenswürdige Images im eigenen lokalen Einsatz ist das Grundgerüst von
narwal erstaunlich schlank, lesbar und schnell. Im Alltag mit fremden Images,
unvertrauenswürdigen Dockerfiles oder fremden `compose.yaml`-Dateien ist das
Werkzeug derzeit jedoch nicht sicher: Mehrere Symlink-Ausbrüche in `pull`,
`load`, `build` und `cp` erlauben das Überschreiben oder Löschen von
Host-Dateien, und `-v SRC:DST:ro` mountet Verzeichnisse still beschreibbar.
Auch im regulären Betrieb brechen typische Abläufe still: `USER` wird überall
ignoriert, `narwal exec` ohne `nsenter` verlässt den Netzwerk-Namespace nicht,
abgeschlossene `-d`-Boxen geben ihre IP nie wieder frei, und Healthchecks mit
Ausgabe zerstören `compose ps --format=json`. Erst nach Schließen der
Sicherheits- und Aufräumlücken (Befunde 1 bis 10) hält narwal den Alltag über
eigene Demos hinaus aus.

## 2. Befunde, nach Schwere sortiert

### 1. Symlink-Ausbruch in Tar-Entpackern (`pull`, `load`, `build ADD`, `cp -`)
- Fundstelle: `internal/narwal/extract.go:74-76,86-94`, `internal/narwal/load.go:177-205,244-257,279-299`, `internal/narwal/cp.go:156-164,269-296`
- Was passiert: In `extractLayer` fehlt `insideRoot` bei `.wh..wh..opq` (`clearDir` löscht über Symlinks Host-Verzeichnisse) und bei `tar.TypeDir`, und `os.MkdirAll` läuft vor `insideRoot`. `untarAll` (`load`, `build ADD`) und `tarIn` (`cp -`) nutzen nur das lexikalische `pathIn` ohne `EvalSymlinks`, und `readDockerSave`/`readOCIArchive` prüfen Archivpfade (`Config`, `Layers`, `blobPath`) nicht auf `..`.
- Auslöser: Layer-Tar mit Symlink `a -> /tmp/opfer` plus `a/.wh..wh..opq`, oder `docker save`-Archiv mit Symlink `a -> /tmp/opfer` plus `a/pwn` bei `narwal load -i evil.tar`.
- Fix: `insideRoot` in `extract.go` vor `clearDir`, `TypeDir` und jedem `os.MkdirAll` prüfen; `untarAll` und `tarIn` auf `insideRoot` umstellen; in `load.go` alle Pfade aus `manifest.json`/`index.json` gegen `pathIn` und `insideRoot` prüfen. Prüfung: Unit-Tests in `narwal_test.go` für `.wh..wh..opq`, `TypeDir`, `a/sub/file`, `untarAll`, `tarIn` und `Config: "../secret"` müssen Fehler liefern und das Außenverzeichnis unverändert lassen (`go test ./internal/narwal`).
- Stufe: am Code belegbar.

### 2. Read-only Bind-Mounts (`:ro`) sind für Verzeichnisse still beschreibbar
- Fundstelle: `internal/narwal/run.go:647-652`, `internal/narwal/compose_up.go:280-290`
- Was passiert: `bindInto` ignoriert `m.ReadOnly` für Verzeichnisse komplett und führt nur `MS_BIND|MS_REC` ohne `MS_RDONLY|MS_REMOUNT` aus. In `compose_up.go:281` zerlegt `strings.Cut(v, ":")` ein `./data:/data:ro` fälschlich in Ziel `"/data:ro"` mit `ReadOnly: false` und löst relative Pfade gegen `cwd` statt `ctx.source` auf.
- Auslöser: `narwal run --rm -v /tmp/host:/mnt:ro alpine sh -c 'touch /mnt/neu'` schreibt auf den Host; `volumes: ["./data:/data:ro"]` in `compose.yaml`.
- Fix: In `run.go:651` bei `m.ReadOnly` ein `unix.Mount("", dst, "", unix.MS_BIND|unix.MS_REC|unix.MS_RDONLY|unix.MS_REMOUNT, "")` nachschalten; in `compose_up.go` `parseMount` mit Basis `ctx.source` nutzen. Prüfung: `narwal run --rm -v /tmp/ro:/mnt:ro alpine sh -c 'touch /mnt/x'` muss mit Exit 1 (`Read-only file system`) scheitern; Unit-Test für Compose-Volume-Parsing mit `:ro` und relativem Pfad.
- Stufe: am Code belegbar (Mount-Wirkung nur auf dem Zielsystem zeigbar).

### 3. Symlink- und `..`-Ausbrüche beim Box-Start (`setupRoot`, `pasta`) und `build`
- Fundstelle: `internal/narwal/run.go:529-533,585-615,642-664`, `internal/narwal/pasta.go:162-168`, `internal/narwal/build.go:318,779,1019,1038-1046`
- Was passiert: `setupRoot` legt vor `pivot_root` Verzeichnisse und Mount-Ziele (`etc/hosts`, `etc/resolv.conf`, `-v`) ohne Symlink-Prüfung im Image an; `writePastaResolv` schreibt direkt in `spec.Rootfs/etc/resolv.conf` (mutiert das geteilte Image und folgt Symlinks auf den Host). In `build.go` prüfen `WORKDIR`, `COPY` und `ADD` das Ziel nicht auf `..`/Symlinks, und `doAdd` lässt `..` sowie `.dockerignore` bei der Quelle ungeprüft.
- Auslöser: Dockerfile mit `ADD ../../../etc/passwd /out` oder `COPY a ../../../tmp/pwn`; Image mit Symlink `etc/resolv.conf -> /tmp/opfer` und `narwal run --net pasta`.
- Fix: `writePastaResolv` nach `boxDir/resolv.conf` schreiben und per Bind-Mount einhängen; `insideRoot` vor jedem Host-Schreibzugriff in `setupRoot` und `build.go`; in `doAdd` dieselbe `..`- und `.dockerignore`-Prüfung wie in `doCopyInto` (`build.go:801-823`). Prüfung: Unit-Tests für `doAdd`/`doCopy` mit `../` in Quelle und Ziel sowie `writePastaResolv` gegen ein Symlink-Rootfs (`go test ./internal/narwal`).
- Stufe: am Code belegbar.

### 4. `narwal exec` ohne `nsenter` betritt den Netzwerk-Namespace nicht
- Fundstelle: `internal/narwal/exec.go:165-171,183-191`
- Was passiert: `nsenter` erhält `-m -u -i -p -n`, aber `fallbackExec` öffnet nur `mnt`, `uts`, `ipc` und `pid` ohne `net` (`unix.CLONE_NEWNET`). Ohne `nsenter` im `PATH` läuft `exec` im Host-Netzwerk - das bricht die Grenze von `--net none` und lässt Healthchecks auf Box-Ports scheitern.
- Auslöser: `PATH` ohne `nsenter`, `narwal run -d --name n --net none alpine sleep 60`, dann `narwal exec n ip -o link` zeigt Host-Interfaces.
- Fix: `{"net", unix.CLONE_NEWNET}` in `joins` (`exec.go:183-191`) aufnehmen. Prüfung: Derselbe Lauf ohne `nsenter` darf in der Box nur `lo` zeigen.
- Stufe: am Code belegbar (Namespace-Wirkung nur auf dem Zielsystem zeigbar).

### 5. `USER` in Image, Dockerfile und `compose.yaml` wird still ignoriert
- Fundstelle: `internal/narwal/store.go:121`, `internal/narwal/run.go:31-43,433-437`, `internal/narwal/build.go:364,500-521`, `internal/narwal/compose.go:41`, `docs/design/narwal-compose-support.md:15`
- Was passiert: `USER` wird überall geparst und für compose als unterstützt dokumentiert, aber `runSpec` hat kein `User`-Feld und `runInRootfs` ignoriert seinen Parameter `user`. Jeder Dienst und jeder `RUN`-Schritt läuft still als UID 0.
- Auslöser: Dockerfile mit `USER nobody` und `RUN id` oder `compose.yaml` mit `user: nobody` ergibt `uid=0(root)`.
- Fix: Entweder `User` in `runSpec` führen, nach `pivot_root` gegen `/etc/passwd` der Box auflösen und `SysProcAttr.Credential` setzen, oder `user:` fail-closed mit Exit 2 ablehnen und Doku anpassen. Prüfung: Box mit `user: nobody` muss `id -u` = `65534` liefern (oder vor Start mit Exit 2 ablehnen).
- Stufe: am Code belegbar.

### 6. Compose-Netze: alle Dienste im ersten Netz, `external: true` wird gelöscht
- Fundstelle: `internal/narwal/compose_up.go:183-197,314-322,457-465`, `internal/narwal/compose.go:35,115-118`
- Was passiert: `ensureNetworks` setzt `ctx.netName = names[0]`, und `startService` ignoriert `svc.Networks` komplett - alle Dienste landen im alphabetisch ersten Netz statt getrennt. Zudem löscht `runComposeDown` jedes Netz aus `project.Networks` per `netDown`, auch bei `external: true`.
- Auslöser: `compose.yaml` mit `networks: {a: {}, b: {}}` und `web.networks: [b]` hängt `web` in `a`; `external: true` wird bei `compose down` entfernt.
- Fix: In `startService` `svc.Networks[0]` verwenden (bei >1 Netz mit Fehler ablehnen); Netze mit `External: true` von `netInit`/`netDown` ausnehmen. Prüfung: Unit-Test für Dienst-Netzzuordnung und `ctxNetworks` (überspringt `External: true`), plus Zwei-Netze-Lauf mit `narwal inspect`.
- Stufe: am Code belegbar.

### 7. Abgeschlossene `-d`-Boxen geben IP, veth und `pasta` nie frei
- Fundstelle: `internal/narwal/start.go:141-150`, `cmd/narwal/main.go:22`
- Was passiert: Im Detach-Pfad startet `launch` eine Goroutine mit `child.Wait(); releaseBoxNet(dir, name)` und kehrt sofort zurück; `os.Exit(0)` beendet die Goroutine augenblicklich. Endet eine `-d`-Box selbst, bleiben IP-Allokation und Netzreste dauerhaft stehen.
- Auslöser: `narwal run -d --name kurz --net boxnet alpine true`, nach 2 s scheitert `narwal net-down` mit `still has 1 box(es)`.
- Fix: Tote Boxen vor `allocate`, `netDown` und `listNetworks` über `readBoxState`/`readExitCode`/`boxAlive` erkennen und per `releaseBoxNet` bereinigen (lazy reaping ohne Daemon). Prüfung: Nach dem Selbst-Ende der `-d`-Box muss `narwal net-down` ohne vorheriges `stop`/`rm` mit Exit 0 durchlaufen.
- Stufe: am Code belegbar.

### 8. PID-Wiederverwendung in `runStop` und `stopPasta` kann fremde Prozesse töten
- Fundstelle: `internal/narwal/box.go:170-183`, `internal/narwal/pasta.go:145-158`
- Was passiert: `runStop` prüft nur `boxAlive(st.PID)` ohne `readExitCode(dir)` und schickt `SIGTERM` und `SIGKILL`; `stopPasta` sendet blind `SIGINT` an `pasta.pid`. Wurde die PID nach dem Box-Ende vom Kernel neu vergeben, trifft das Signal einen fremden Host-Prozess.
- Auslöser: Beendete Box mit vorhandener `exit`-Datei und wiederverwendeter PID in `status.json` -> `narwal rm <name>` tötet den neuen Prozess.
- Fix: In `runStop` zuerst `readExitCode(dir)` prüfen und zusätzlich Prozess-Startzeit (`/proc/<pid>/stat` Feld 22) gegen `st.Created` abgleichen; in `stopPasta` `/proc/<pid>/comm == "pasta"` prüfen. Prüfung: Unit-Test mit Fake-Box (`exit` vorhanden, `PID` auf Hilfsprozess `sleep 30`), `runStop(..., true)` darf den Hilfsprozess nicht beenden.
- Stufe: am Code belegbar.

### 9. Fehlerpfade zerstören Images/Boxen oder hinterlassen unlöschbare Reste
- Fundstelle: `internal/narwal/pull.go:270-308`, `internal/narwal/run.go:225-239,278-281`, `internal/narwal/start.go:77-81,95-114`, `internal/narwal/build.go:1096-1105`
- Was passiert: `pull` löscht das bestehende Image vor dem Download (`pull.go:270`), sodass ein abgebrochener Refresh das Image vernichtet; `start.go:79` löscht bei `child.Start()`-Fehler auch bei `start`/`restart` die ganze Box; `run.go:236-239` und `start.go:95-114` hinterlassen ein leeres `boxes/<name>` ohne `status.json`, das `run` blockiert und `rm` ablehnt; `fetchURL` löscht `build/add-*` nie.
- Auslöser: `narwal run --name x --net boxnet --network fehlt alpine true`, danach scheitern sowohl `narwal run --name x alpine true` als auch `narwal rm x`.
- Fix: `pull` wie `load` (`load.go:120-146`) über Staging-Verzeichnis und atomares `os.Rename` führen; `launch` nur bei neuem `run` `os.RemoveAll(dir)` erlauben; bei `run.go:236-239` und `start.go:95-114` `dir` entfernen; `fetchURL`-Tempdatei per `defer os.Remove` räumen. Prüfung: Reproduktion des `fehlt`-Ablaufs oben - zweites `narwal run --name x` muss gelingen.
- Stufe: am Code belegbar.

### 10. Fehlende Namensprüfung (`../`) für Boxen, Compose-Projekte und Netze
- Fundstelle: `internal/narwal/run.go:218-229`, `internal/narwal/store.go:205`, `internal/narwal/compose_up.go:26-28,374-394`, `internal/narwal/netcmd.go:18-20,113`
- Was passiert: `--name`, `compose.yaml` (`name:` und `container_name:`), `net-init --net` und `network create` erlauben `/` und `..`, wodurch Verzeichnisse und JSON-Dateien außerhalb des vorgesehenen Store-Unterordners angelegt werden.
- Auslöser: `narwal run --name ../images/test alpine true` oder `compose.yaml` mit `name: ../../tmp/escape`.
- Fix: Gemeinsame Prüfung `validName(s)` (`[A-Za-z0-9][A-Za-z0-9_.-]*`, kein `.`/`..`) an allen vier Eingängen. Prüfung: Unit-Tests für `validName` und `loadCompose` mit `../`-Werten müssen Fehler liefern.
- Stufe: am Code belegbar.

### 11. `compose ps --format=json` wird durch Healthcheck-Ausgaben ungültig
- Fundstelle: `internal/narwal/compose_up.go:637,749,767`
- Was passiert: `runComposePs` reicht sein eigenes `stdout` an `runHealthTest` und weiter an `runExec` durch. Jeder Healthcheck mit Ausgabe (`redis-cli ping`, `pg_isready`, `curl`) schreibt Klartext mitten in den JSON-Strom.
- Auslöser: `compose.yaml` mit `healthcheck: {test: ["CMD-SHELL", "echo ok"]}`, dann `narwal compose ps --format=json | jq -s .` schlägt fehl.
- Fix: In `runHealthTest` `/dev/null` als `stdout`/`stderr` an `runExec` übergeben. Prüfung: Dienst mit `echo ok`-Healthcheck starten, `narwal compose ps --format=json | jq -s -e 'length == 1'` muss Exit 0 liefern.
- Stufe: am Code belegbar.

### 12. Getaggte Images (`narwal tag`) scheitern in `build`, `compose`, `cp` und `rmi`
- Fundstelle: `internal/narwal/build.go:485,1255`, `internal/narwal/cp.go:134,145`, `internal/narwal/store.go:161-174`
- Was passiert: `imageForBuild` (genutzt von `build` und `compose`), `resolveSide` (`cp`) und `runRmi` öffnen `imageDir(r.key())` statt `imageDirResolved(r.key())`. Ein per `narwal tag` angelegter Name wird dort nicht gefunden und lässt sich mit `rmi` nicht entfernen.
- Auslöser: `narwal tag alpine mybase`, dann `narwal rmi mybase` (`no image`) oder `narwal cp mybase:/etc/alpine-release -` (`no such box or image`).
- Fix: `imageDirResolved` in `build.go:485` und `cp.go:134,145` nutzen; in `runRmi` auch `alias`-Dateien erkennen und beim Entfernen eines Alias nur das Alias-Verzeichnis löschen. Prüfung: Unit-Test in `view_test.go`, der nach `runTag` `imageForBuild`, `resolveSide` und `runRmi` auf dem Alias prüft.
- Stufe: am Code belegbar.

### 13. Fehlendes `--help` je Unterbefehl, ignorierte Flags und irreführende Meldungen
- Fundstelle: `internal/narwal/narwal.go:29-30,108-111`, `internal/narwal/box.go:49-61,94-104`, `internal/narwal/compose.go:336,396,413`, `internal/narwal/compose_up.go:292-298`, `internal/narwal/run.go:168`, `internal/narwal/cp.go:35,62,123-139`
- Was passiert: `ps` und `images` ignorieren unbekannte Flags (`--bogus`, `--help`) still mit Exit 0, `run --help` liefert `unknown flag`, `pull --help` zieht `"--help"`. Außerdem erzeugt `ports: ["80"]` in compose ungültiges `":80"`, `cp` auf gestoppten Boxen fällt wegen stets vorhandenem `upper/` nie auf das Image-Rootfs zurück, `cp.go:62` nennt das nicht existierende `docs/design/akmesh.md`, `compose.go:396` vertauscht foreground/detached, `run.go:168` verschweigt `pasta`.
- Auslöser: `narwal ps --bogus` (Exit 0), `compose.yaml` mit `ports: ["80"]`, `narwal cp stoppedbox:/etc/alpine-release .`.
- Fix: Unbekannte Flags überall mit Exit 2 ablehnen; `-h`/`--help` je Unterbefehl ausgeben; in `compose_up.go:297` leeren Host-Port explizit behandeln; in `cp.go:124` Existenz der Zieldatei in `upper/` prüfen; Texte korrigieren. Prüfung: Unit-Tests für `runPS`/`runImages` mit `--bogus` (Exit 2), `compose` Short-Port und `cp`-Fallback.
- Stufe: am Code belegbar.

### 14. TLS-Downgrade zu breit, `build --net boxnet` unverdrahtet, Test-Doku veraltet
- Fundstelle: `internal/narwal/pull.go:34-40`, `internal/narwal/build.go:99,500-533`, `README.md:27-30`, `AGENTS.md`
- Was passiert: `pull.go:36` wechselt bei `HasPrefix(host, "localhost") || Contains(host, "127.0.0.1")` auf HTTP, was auch `localhost.evil.com` trifft. `build --net boxnet` vergibt keine `NetName`/`NetIP` und scheitert beim ersten `RUN`. `README.md:29-30` und `AGENTS.md` behaupten, `go test ./...` starte echte Boxen mit root und `alpine`, obwohl nur schnelle Unit-Tests laufen.
- Auslöser: `narwal pull localhost.evil.com/app`; `narwal build --net boxnet .`.
- Fix: In `pull.go:36` Host per `net.SplitHostPort` exakt gegen `"localhost"` und `"127.0.0.1"` prüfen; `build --net boxnet` an `allocateOn` anbinden oder ablehnen; `README.md`/`AGENTS.md` korrigieren. Prüfung: Unit-Test für `registry.url` mit `localhost.evil.com` (`https://`) und `localhost:5000` (`http://`).
- Stufe: am Code belegbar.

## 3. Was ich nicht gelesen habe (und warum es zählen könnte)

- `docs/measurements.md`: enthält die 22 Messabschnitte; könnte dokumentierte bewusste Grenzen enthalten, die als Designentscheidung gedacht sind.
- `internal/narwal/view_test.go`, `compose_test.go`, `net_test.go`, `dockerfile_test.go`, `dockerignore_test.go`: nicht gelesen; dort könnte sichtbar sein, welche Randfälle bereits gepinnt sind und wo Test-Annahmen zu locker sind.
- `.github/workflows/test.yml` und `.beads/`: nicht gelesen; offene oder frühere Tickets (außer der Vorgabe im Auftrag) wurden nicht gegengeprüft.
- Kein Lauf gegen echte Boxen/Kernel (bewusst außerhalb des Auftrags); Kernel-Verhalten (insbesondere Mount-Flags, Overlay-Fallback, `pasta` als Nicht-root) ist daher aus dem Code abgeleitet.

## 4. Was gut ist

- Klare, kleine Codebasis ohne Daemon und ohne versteckte Abhängigkeiten (`go.mod` hat nur 4 direkte Abhängigkeiten); `go test ./...`, `go vet ./...` und `gofmt` sind sauber und schnell.
- Gute Grundentscheidungen im Entwurf: striktes `KnownFields(true)` in `compose.go:200`, Digest-Prüfung vor dem Entpacken in `pull.go:240-244`, stabiles `imageDirResolved`-Konzept in `store.go:164-174`, `flock`-Sperre für IP-Allokation in `net.go:145-166`, saubere Windows-Abgrenzung per `SetForward` in `narwal_windows.go` und Fail-closed-Prüfung auf `AKMESH_POLICY` in `cmd/narwal/main.go:17-21`.
- Die vorhandenen Kommentare begründen fast jede Kernel- und Kompatibilitätsentscheidung mit konkreten Messdaten statt Vermutungen.

## Stand am 06.12.2026, abends: alle Befunde geschlossen

Der Tracker ist leer. Jeder Befund hat einen Commit, einen Beleg (Test oder
Messung am Binary) und einen Schließgrund, der die Grenze der Prüfung nennt.
Die Messungen stehen in docs/measurements.md, die Abschnitte nennen den Befehl.

- Befund 1, narwal-f5k: 08ccf83. Symlink-Ausbruch beim Entpacken, mit Tests und
  einem load-Lauf.
- Befund 2, narwal-pbb: 7101861. Ein Verzeichnis mit :ro ist schreibgeschuetzt,
  Quelle ist das Verzeichnis der compose-Datei.
- Befund 3, narwal-nh9: 8c5c494. Kein Schreiben folgt einem Symlink aus dem
  Image; ADD liest wie COPY.
- Befund 4, narwal-u92: df54bd0. exec betritt den Net-Namespace auch ohne
  nsenter. Grenze: kein Unit-Test, der Pfad braucht root.
- Befund 5, narwal-7ny: c1e97fa. USER aus Image, Dockerfile und compose. Grenze:
  das Verweigern auf einem Nicht-root-Host ist nicht gemessen.
- Befund 6, narwal-9f1: 7083549. Jeder Dienst in seinem Netz, external bleibt
  liegen.
- Befund 7, narwal-ue7: d707856. Tote -d-Eintraege geben die Adresse frei, bevor
  neu vergeben wird.
- Befund 8, narwal-46o: 117d554, Testkorrektur 7555dbf und 9824f79. Die
  PID-Identitaet laeuft ueber /proc/<pid>/cmdline.
- Befund 9, narwal-s68: 174d845. pull baut in .incoming und tauscht, start und
  restart loeschen keine bestehende Box, run und rm raeumen Reste, ADD raeumt
  seine Tempdatei. Grenze: der Startfehler-Pfad ist nur im Code belegt.
- Befund 10, narwal-az0: d967115. Eine Namenspruefung fuer alles, was ein Pfad
  wird; bewusst strenger als docker.
- Befund 11, narwal-ixs: 39042a7. Der Healthcheck schreibt nach /dev/null, ps
  --format=json bleibt gueltig (mit jq gemessen).
- Befund 12, narwal-un1: 37dc146. Getaggte Images funktionieren in build, cp und
  rmi; rmi auf einem Tag loescht nur den Tag.
- Befund 13, narwal-7ue: 4401c0b. --help je Unterbefehl, unbekannte Flags mit
  Exit 2, leere Host-Ports abgelehnt, cp liest aus gestoppten Boxen, zwei
  Meldungen korrigiert.
- Befund 14, narwal-p9m: 1b5e3fa. http nur fuer den Host selbst, build --net
  boxnet verdrahtet, README und AGENTS sagen, was die Tests brauchen.

Nebenbei gefunden und ebenfalls geschlossen: narwal-2xf (exec lief als root,
50ee88e), narwal-n7a (rm ohne -f, e9528f0), narwal-mcp (49a-Vergleich mit
docker: Step-Zeilen, Tag ersetzen, EXPOSE und LABEL, f56e0d8) und narwal-gcm
(Ausgabeform bleibt, 649d71d).
