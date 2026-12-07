# Planner-Empfehlung: Rootless-Mehr-ID-Mapping (narwal-91g) und Supplementary-Gruppen (narwal-88t)

Stand: 07.12.2026
Bezugs-Commit: 085d426 (Branch main, /root/narwal)
Legende Belegstufen: [A] am Code oder in docs/measurements.md direkt geprüft; [H] aus Linux-Kernel-/POSIX-Semantik abgeleitet, am Zielsystem noch zu messen.

## 1. Empfehlung in Kurzform

1. narwal-88t (P1, Supplementary-Gruppen im Root-Pfad) sofort beheben. Kleiner Eingriff (~25-40 Zeilen in start.go, run.go und exec.go), keine Host-Abhängigkeit, schließt ein gemessenes Isolationsleck im Hauptbetriebsmodus (Root-Host und WSL).
2. narwal-91g (P2, Rootless-Mehr-ID über newuidmap/newgidmap + /etc/subuid) NICHT als Standard-Muss bauen, sondern nur, wenn unprivilegierte Standalone-Linux-Läufe mit Dritt-Images (USER != 0, ohne -u 0) ein echtes Ziel sind. Grund: Der eigentliche Preis liegt nicht im Parser für /etc/subuid, sondern in drei Folgebaustellen (Aufräumen fremd-eigner Unterverzeichnisse in upper/, narwal exec ohne CLONE_NEWUSER, Unvereinbarkeit mit akmesh-Landlock wegen PR_SET_NO_NEW_PRIVS).
3. Falls narwal-91g gebaut wird: erst narwal-88t abschließen, dann den unten dokumentierten Weg mit Sync-Pipe umsetzen, und die Alternative "ohne subuid die gewünschte ID direkt auf den Aufrufer mappen (ohne 0)" verwerfen - sie scheitert an der re-exec-Architektur von narwal.

## 2. Rangfolge nach Kosten

### Rang 1 (P1): narwal-88t - Supplementary-Gruppen im Root-Pfad

- Was heute bricht [A]:
  - Gemessen (.beads/issues.jsonl:14): Als root gestartet zeigt /proc/self/status in der Box "Groups: 0 0 65534 ..." (12 Host-Gruppen des Aufrufers, darunter disk). Eine Host-Datei 1001:disk (0640) im Bind-Mount war in der Root-Box lesbar.
  - Code-Ursache [A]:
    - internal/narwal/start.go:324-326 gibt bei spec.UID == 0 && spec.GID == 0 immer setgroups = false zurück - auch wenn os.Geteuid() == 0 ist. Go schreibt dadurch "deny" in /proc/<pid>/setgroups.
    - internal/narwal/run.go:483 überspringt applyUser komplett, sobald ids.isRoot() gilt; unixSetgroups wird im Root-Pfad nie gerufen.
    - Nebenfund [A]: internal/narwal/exec.go:195-200 (nsenter bei UID/GID 0) und internal/narwal/exec.go:261-267 (fallbackExec setzt Credential nur bei UID != 0 || GID != 0) leeren die Supplementary-Gruppen bei "narwal exec" in eine Root-Box ebenfalls nicht.
- Was der Fix kostet:
  - Gering: ca. 25-40 Zeilen Code plus Unit-Test und eine Live-Probe. Keine neuen Abhängigkeiten, kein Architekturumbau.
- Was es kostet, es zu lassen:
  - Hoch: Stille Rechteausweitung über Host-Gruppen in jeder Root-Box (Linux-Root und Windows-WSL-Distro). Widerspricht der Regel "Fail closed" aus AGENTS.md.

### Rang 2 (P2): narwal-91g - Rootless mehr als eine ID (newuidmap/newgidmap + /etc/subuid)

- Was heute bricht [A]:
  - Gemessen (docs/measurements.md:994-997, .beads/issues.jsonl:17): Als Nicht-root (UID 1000) lehnt narwal "run -u 4321" und jedes Image mit "USER 4321" (oder USER nobody/postgres/node) mit Exit 125 ab ("an unprivileged user namespace can map one id, not 0 and 4321", internal/narwal/start.go:327-329).
  - Einordnung [A]: Im Gegensatz zu podman (docs/measurements.md:1008-1010) bricht das Entpacken von Images bei narwal ohne subuid NICHT, weil internal/narwal/extract.go:65-139 kein Chown/Lchown ausführt - alle entpackten Dateien gehören dem Aufrufer.
  - Nicht betroffen [A]:
    - Root-Betrieb auf Linux (start.go:330-340 mappt 0 und spec.UID/spec.GID direkt).
    - Windows über narwal.exe (WSL-Distro startet /bin/narwal als root, docs/measurements.md:756,782).
    - akmesh narwal unter Landlock: Landlock setzt PR_SET_NO_NEW_PRIVS voraus, womit setuid-Binaries wie newuidmap/newgidmap vom Kernel ignoriert werden [H].
- Was der Fix kostet:
  - Kernbau (Mapping + Sync): mittel, ca. 180-250 Zeilen Code + Tests (Parser für /etc/subuid und /etc/subgid, LookPath für newuidmap/newgidmap, Sync-Pipe zwischen launch in start.go und initBox in run.go, Bereichsprüfung für UID/GID/Groups).
  - Versteckte Folgekosten (entscheidend!):
    1. Aufräumen von upper/ und work/ [H]: Legt eine Rootless-Box unter -u 4321 ein Unterverzeichnis an (z. B. mkdir -p /tmp/a/b), gehört upper/tmp/a auf dem Host der Sub-ID 204320 (0755). Der Host-Nutzer 1000 kann b darin nicht löschen - os.RemoveAll(dir) in cleanup() (start.go:39), narwal rm und narwal build scheitern mit EACCES. Lösung kostet einen eigenen Cleanup-Helfer im gemappten User-Namespace (wie podman unshare rm) oder das Belassen von PID 1 auf userns-root (Credential erst am Enkelkind).
    2. narwal exec [A/H]: internal/narwal/exec.go:195-267 betritt weder per nsenter (-U) noch in fallbackExec den User-Namespace (CLONE_NEWUSER). In Go scheitert setns(CLONE_NEWUSER) wegen Multi-Threading mit EINVAL [H]. Rootless-exec in eine Mehr-ID-Box erfordert daher einen Umbau in exec.go (nsenter -U -S <uid> -G <gid> oder ehrliche Ablehnung).
    3. Host-Bind-Mounts [A]: Gemessen in docs/measurements.md:1005-1012 - Dateien, die -u 4321 in -v schreibt, landen außen als 204320 und sind für Nutzer 1000 ohne sudo nicht löschbar.
    4. Host-Abhängigkeit: Setzt shadow-uidmap (setuid-root newuidmap/newgidmap) und gepflegte /etc/subuid + /etc/subgid voraus. Auf minimalem Alpine fehlt beides standardmäßig.
    5. pasta-Timing [H]: startPasta (start.go:161-171) greift auf /proc/<pid>/ns/net zu. Wenn initBox sich selbst per applyUser (run.go:484) auf 4321 umsetzt (Host-UID 204320), bevor pasta den Deskriptor öffnet, kann pasta (als Host-UID 1000) EACCES bekommen.
- Was es kostet, es zu lassen:
  - Gering bis mittel: Unprivilegierte Linux-Nutzer können Images mit USER != 0 nur mit "-u 0" oder als root starten. Die Ablehnung ist fail-closed (Exit 125 mit klarer Begründung), und README.md:93-109 dokumentiert diese Grenze bereits wörtlich.

## 3. Beide Tickets zusammen denken: Überschneidung und Reihenfolge

Beide Tickets berühren exakt dieselben zwei Funktionen:
1. internal/narwal/start.go:321-341 (userNamespaceMappings) und start.go:100-110 (launch)
2. internal/narwal/run.go:479-490 (initBox -> applyUser)

Warum die Reihenfolge zwingend "erst narwal-88t, dann narwal-91g" ist:
- In start.go:324-326 entscheidet userNamespaceMappings über GidMappingsEnableSetgroups (also /proc/<pid>/setgroups = "allow" vs. "deny").
- Regel für setgroups:
  - Root-Host (os.Geteuid() == 0): GidMappingsEnableSetgroups = true IMMER (auch bei spec.UID == 0 && spec.GID == 0), damit initBox unixSetgroups(nil) aufrufen darf.
  - Nicht-root ohne newgidmap (Single-Mapping): GidMappingsEnableSetgroups MUSS false bleiben, sonst lehnt der Linux-Kernel das Schreiben von gid_map mit EPERM ab (user_namespaces(7)). In diesem Fall steht "deny" in /proc/self/setgroups, und das Kind darf setgroups(2) nicht aufrufen.
  - Nicht-root mit newgidmap (narwal-91g): newgidmap hat CAP_SETGID im Eltern-Namespace und lässt /proc/<pid>/setgroups auf "allow". Das Kind kann und soll dann ebenfalls unixSetgroups(nil) (bzw. spec.Groups) ausführen.
- Wenn initBox für narwal-88t vor dem Aufruf von unixSetgroups prüft, ob /proc/self/setgroups "allow" enthält, funktioniert genau dieselbe Logik ohne Sonderfall für alle drei Modi: Root-Host, Rootless-Single-Mapping und (später) Rootless-newgidmap.

Zusätzlicher Befund an derselben Stelle [A]:
- internal/narwal/start.go:335-337 mappt im Root-Pfad nur 0 und spec.GID, aber NICHT zusätzliche Gruppen aus spec.Groups (z. B. wheel=10 bei "USER app", internal/narwal/user.go:81-85). Enthält spec.Groups eine weitere GID, schlägt unixSetgroups(u.Groups) in user.go:176 mit EINVAL fehl [H]. Im selben Zug mit narwal-88t sollte gidMap alle eindeutigen IDs aus spec.Groups aufnehmen.
- internal/narwal/start.go:100-104 ruft bei Fehler von userNamespaceMappings kein cleanup() auf (anders als Zeilen 50 und 56), lässt also ein leeres Box-Verzeichnis zurück.

## 4. Konkreter Umsetzungsweg für narwal-88t (P1, zuerst)

1. internal/narwal/start.go:321-341 (userNamespaceMappings):
   - Bei os.Geteuid() == 0 immer setgroups = true liefern, auch wenn spec.UID == 0 && spec.GID == 0.
   - Alle GIDs aus spec.Groups (dedupliziert, != 0) zusätzlich zu 0 und spec.GID in gidMap eintragen.
   - In launch (start.go:101-104) vor "return 125" cleanup() aufrufen.
2. internal/narwal/run.go:479-490 (initBox):
   - Auch wenn ids.isRoot() gilt: prüfen, ob /proc/self/setgroups == "allow" (TrimSpace); wenn ja, unixSetgroups(nil) aufrufen und bei Fehler fail-closed mit Exit 125 abbrechen. Wenn "deny" (unprivilegiertes Single-Mapping): nicht aufrufen.
3. internal/narwal/exec.go:195-200 und 261-267:
   - Prüfen und angleichen: Bei "narwal exec" in eine Root-Box (spec.UID == 0 && spec.GID == 0) darf der Befehl die Host-Supplementary-Gruppen ebenfalls nicht erben. In fallbackExec Credential auch für Root setzen (Groups: []uint32{}, NoSetGroups: false) bzw. bei nsenter prüfen, ob --clear-groups oder fallbackExec nötig ist (nsenter-Version auf Alpine gegenprüfen!).
4. Abnahmekriterium für narwal-88t:
   - Unit-Test für userNamespaceMappings (Root mit UID/GID 0 -> setgroups=true; Root mit spec.Groups=[2000,10] -> beide GIDs in gidMap; Nicht-root mit UID/GID 0 -> setgroups=false).
   - Live-Messung als root:
     - Host-Datei /tmp/t88/secret (1001:disk, 0640, Inhalt "geheim").
     - narwal run --rm -v /tmp/t88:/m alpine sh -c 'grep ^Groups: /proc/self/status; cat /m/secret' -> erwartet: "Groups:" leer (oder nur 0), cat liefert "Permission denied", Exit != 0.
     - narwal run --rm -u 1000:disk -v /tmp/t88:/m alpine cat /m/secret -> erwartet: "geheim", Exit 0.
     - Laufende Root-Box + "narwal exec <box> cat /m/secret" -> erwartet: "Permission denied".

## 5. Konkreter Umsetzungsweg für narwal-91g (P2, falls entschieden)

### Warum Go's SysProcAttr allein nicht reicht

Go's syscall.SysProcAttr.UidMappings/GidMappings (internal/narwal/start.go:105-110) schreibt /proc/<pid>/uid_map und gid_map direkt aus dem Elternprozess. Ohne root erlaubt der Kernel dort nur eine einzige Zeile (0 -> euid, Größe 1). Ein 2-Zeilen-Mapping über SysProcAttr scheitert beim child.Start() mit EPERM.

Der einzige Weg für mehrere IDs ohne root ist der von podman/docker rootless:
- SysProcAttr.UidMappings und GidMappings bleiben nil (leere Maps beim Clone).
- Der Elternprozess ruft nach child.Start() die setuid-Helfer newuidmap und newgidmap mit child.Process.Pid auf.
- Das Kind (initBox) darf vorher nichts tun, was gemappte IDs oder Capabilities braucht - es braucht eine Synchronisation.

### Schrittfolge und betroffene Stellen

1. Neues Modul internal/narwal/subid.go (//go:build linux):
   - subIDRange{Start, Count uint32}
   - readSubID(file, user string, uid int) (subIDRange, bool, error):
     - Liest /etc/subuid bzw. /etc/subgid (Pfad als Paketvariable subuidPath / subgidPath für Unit-Tests mit Fixtures, wie passwdPath/groupPath in user.go:24-25).
     - Nutzername für os.Getuid() aus Host-/etc/passwd auflösen (nicht aus $USER).
     - Zeile passt, wenn Feld 0 == username ODER Feld 0 == strconv.Itoa(uid).
     - Erstes passendes Paar (start, count) mit count > 0 zurückgeben.
   - findIDMapTools() (uidmapBin, gidmapBin string, err error):
     - exec.LookPath("newuidmap") und exec.LookPath("newgidmap") (Namen als Paketvariablen für Tests, wie pastaBinary in pasta.go:15).
     - Fehlt eines: klarer Fehler mit Hinweis auf das Paket (Alpine: shadow-uidmap, Debian/Ubuntu: uidmap).

2. Entscheidungslogik in internal/narwal/start.go (userNamespaceMappings -> erweitern zu Mapping-Plan):
   - Statt nur (uidMap, gidMap, setgroups, err) eine Struktur nsMapping liefern, die zwei Modi unterscheidet:
     - Direkt-Mapping (Root-Host oder Nicht-root Single-Mapping): wie heute über SysProcAttr.
     - Externes Mapping (newuidmap/newgidmap): SysProcAttr.UidMappings/GidMappings bleiben nil; nsMapping trägt die Argumente:
       - uidArgs: [0, hostUID, 1, 1, subUID.Start, subUID.Count]
       - gidArgs: [0, hostGID, 1, 1, subGID.Start, subGID.Count]
   - Fallmatrix für os.Geteuid() != 0:
     - Fall A: /etc/subuid UND /etc/subgid haben Eintrag für den Aufrufer UND newuidmap + newgidmap sind im PATH:
       - Bereichsprüfung VOR child.Start(): spec.UID <= subUID.Count, spec.GID <= subGID.Count, alle g in spec.Groups <= subGID.Count. Wenn nicht: Exit 125 mit Meldung, welche ID außerhalb des Bereichs (1..Count) liegt.
       - Externes Mapping nutzen (auch bei spec.UID == 0 && spec.GID == 0, damit Images mit mehreren IDs und chown innerhalb der Box genauso funktionieren wie bei docker rootless - alternativ nur bei Bedarf; einheitlich immer mit subuid ist konsistenter mit docker/podman).
     - Fall B: Kein Eintrag in /etc/subuid oder /etc/subgid:
       - Rückfall auf Single-Mapping (0 -> hostUID, 0 -> hostGID, setgroups = false).
       - Wenn spec.UID == 0 && spec.GID == 0: startet normal wie heute.
       - Wenn spec.UID != 0 || spec.GID != 0: Exit 125 mit ehrlicher Begründung ("user %q needs root or a /etc/subuid + /etc/subgid entry for this user; without subids an unprivileged user namespace can map only uid 0").
       - WICHTIG zur offenen Frage im Ticket ("oder die gewünschte id auf den Aufrufer mappen"): VERWERFEN. Durch narwals re-exec (child.Start() führt execve auf /proc/self/exe __init aus) löscht der Linux-Kernel bei execve mit euid != 0 alle Capabilities [H]. initBox hätte danach weder CAP_SYS_ADMIN noch CAP_SYS_CHROOT und würde sofort in setupRoot() (MS_PRIVATE, overlay, /proc, pivot_root) mit EPERM scheitern.
     - Fall C: /etc/subuid + /etc/subgid vorhanden, aber newuidmap oder newgidmap fehlt im PATH:
       - Wenn spec.UID == 0 && spec.GID == 0: Rückfall auf Single-Mapping (Container-Root läuft weiter ohne Host-Installation).
       - Wenn spec.UID != 0 || spec.GID != 0: Exit 125 mit konkretem Grund ("user %q needs newuidmap and newgidmap (package: shadow-uidmap / uidmap), not found in PATH"). Kein stiller Rückfall auf root.
     - Fall D: newuidmap/newgidmap vorhanden, aber Aufruf schlägt fehl (z. B. kein setuid-Bit, fehlende File-Caps, oder akmesh-Landlock mit PR_SET_NO_NEW_PRIVS):
       - Kind beenden (child.Process.Kill(); child.Wait(); cleanup()), stderr von newuidmap/newgidmap ausgeben, Exit 125. Kein stiller Rückfall.

3. Synchronisation Elternprozess <-> Kind (internal/narwal/start.go:launch <-> internal/narwal/run.go:initBox):
   - In launch() (start.go:80-124), nur wenn externes Mapping aktiv:
     - Pipe anlegen: syncR, syncW, err := os.Pipe().
     - child.ExtraFiles = []*os.File{syncR} (wird im Kind fd 3).
     - child.Env = append(os.Environ(), "NARWAL_WAIT_MAP=3").
     - child.Start(), danach syncR.Close() im Elternprozess.
     - newuidmap <child.Pid> 0 <hostUID> 1 1 <subUID.Start> <subUID.Count> ausführen.
     - newgidmap <child.Pid> 0 <hostGID> 1 1 <subGID.Start> <subGID.Count> ausführen.
     - Bei Fehler: syncW.Close(), child.Process.Kill(), child.Wait(), cleanup(), Exit 125.
     - Bei Erfolg: syncW.Write([]byte("ok\n")); syncW.Close() -> weckt initBox sofort ohne Polling.
   - In initBox() (internal/narwal/run.go:436, ganz am Anfang, VOR os.OpenFile(exitFile) und setupRoot):
     - Wenn os.Getenv("NARWAL_WAIT_MAP") gesetzt ist: fd öffnen (os.NewFile(uintptr(fd), "map-sync")), bis EOF lesen, prüfen ob "ok" kam, schließen. Kommt kein "ok" (Elternprozess abgebrochen), sofort mit Exit 125 beenden.
     - Danach weiter wie gewohnt: spec.json lesen, exitFile öffnen, setupRoot, applyUser (bzw. setgroups leeren).

4. Pflicht-Nacharbeiten, damit narwal-91g im Alltag nicht bricht:
   - Cleanup von upper/ und work/: Wenn initBox PID 1 selbst auf 4321 wechselt, kann der Elternprozess (Host-UID 1000) Unterverzeichnisse in upper/ (Host-UID 204320) nicht löschen. Entweder:
     - (Option 1, sauberer) initBox bleibt userns-root und setzt Credential erst am Kindprozess (wie exec.go:264), und räumt optional oder per eigenem __rm-Helfer im User-Namespace auf; das löst zugleich das pasta-Zugriffsrisiko auf /proc/<pid>/ns/net.
     - (Option 2) cleanup() / runRm / build.go rufen bei EACCES einen kurzen userns-Helfer mit demselben subuid-Mapping zum Entfernen von upper/ auf.
   - narwal exec (internal/narwal/exec.go): Entweder Rootless-exec per nsenter -t PID -U -m -u -i -p -n -S <uid> -G <gid> verdrahten oder Rootless-exec auf Nicht-Root-Boxen ehrlich mit Begründung ablehnen.
   - README.md:93-109 aktualisieren, sobald das Verhalten geändert wird.

## 6. Prüfungen, die den Fix beweisen

### Unit-Tests (ohne root, laufen in CI mit go test ./internal/narwal -count=1)

1. Sub-ID-Parser (subid_test.go):
   - Match über Benutzername, Match über numerische UID, Kommentar-/Leerzeilen, fehlender Eintrag, kaputte Zeile -> gibt erwarteten Bereich oder "nicht gefunden".
2. Mapping-Entscheidung (start_test.go / user_test.go):
   - Root + UID/GID 0 -> Direkt-Mapping, setgroups=true.
   - Root + UID 1000, GID 2000, Groups [2000, 10] -> Direkt-Mapping mit 0, 2000, 10 in gidMap, setgroups=true.
   - Nicht-root + subuid (200000:65536) + Stub-newuidmap/newgidmap + -u 4321 -> externes Mapping mit [0 hostUID 1 1 200000 65536].
   - Nicht-root + subuid (200000:1000) + -u 4321 -> Fehler (ID 4321 außerhalb 1..1000).
   - Nicht-root + kein subuid + UID 0 -> Direkt-Mapping (Single), setgroups=false.
   - Nicht-root + kein subuid + -u 4321 -> Fehler mit Exit-Grund (wie heute).
   - Nicht-root + subuid vorhanden + newuidmap fehlt -> UID 0 fällt auf Single-Mapping zurück; -u 4321 liefert Fehler mit Paketnamen.

### Live-Proben am gebauten Binary (WSL2 Alpine, Host-Nutzer martin = UID 1000)

Voraussetzung: `go build -o /tmp/nw/narwal ./cmd/narwal`, Store-Kopie unter `/tmp/nw/store` mit `alpine` (gehört martin:martin), Testverzeichnis `/tmp/nw/out` (0777).

1. Fall MIT /etc/subuid und /etc/subgid (`martin:200000:65536`) und installiertem `newuidmap`/`newgidmap`:
   - Befehl:
     `su -s /bin/sh martin -c 'HOME=/tmp/nw NARWAL_ROOT=/tmp/nw/store /tmp/nw/narwal run --rm -u 4321 -v /tmp/nw/out:/d alpine sh -c "id; cat /proc/self/uid_map; touch /d/x; mkdir -p /tmp/a/b"'`
   - Erwartete Ausgabe:
     - `uid=4321 gid=4321`
     - `uid_map` enthält zwei Zeilen: `0 1000 1` und `1 200000 65536`
     - Exit 0 (inkl. sauberem Aufräumen von `/tmp/a/b` durch `--rm`, kein hängendes Box-Verzeichnis unter `/tmp/nw/store/boxes/`)
   - Gegenprobe außen:
     `ls -ln /tmp/nw/out/x` -> Besitzer `204320 204320` (oder `204320 204320` bei `-u 4321`, analog zu `200000 + (4321 - 1)`).
   - Gegenprobe Gruppen-Isolation (narwal-88t im Rootless-newgidmap-Pfad):
     `su -s /bin/sh martin -c 'HOME=/tmp/nw NARWAL_ROOT=/tmp/nw/store /tmp/nw/narwal run --rm alpine grep ^Groups: /proc/self/status'`
     -> erwartet: `Groups:` leer (oder nur `0`), keine geerbten `65534`-Einträge.

2. Fall OHNE /etc/subuid-Eintrag (Eintrag für `martin` entfernt):
   - Befehl A (Container-Root):
     `su -s /bin/sh martin -c 'HOME=/tmp/nw NARWAL_ROOT=/tmp/nw/store /tmp/nw/narwal run --rm alpine id'`
     -> erwartet: `uid=0(root) gid=0(root)`, Exit 0.
   - Befehl B (fremde UID):
     `su -s /bin/sh martin -c 'HOME=/tmp/nw NARWAL_ROOT=/tmp/nw/store /tmp/nw/narwal run --rm -u 4321 alpine id'`
     -> erwartet: Exit 125, Fehlermeldung nennt fehlenden `/etc/subuid`-Eintrag und das Ein-ID-Limit.

3. Fall OHNE `newuidmap` im PATH (mit vorhandenem `/etc/subuid`-Eintrag):
   - Befehl A (Container-Root):
     `su -s /bin/sh martin -c 'PATH=/bin HOME=/tmp/nw NARWAL_ROOT=/tmp/nw/store /tmp/nw/narwal run --rm alpine id'`
     -> erwartet: `uid=0(root) gid=0(root)`, Exit 0 (Rückfall auf Single-Mapping).
   - Befehl B (fremde UID):
     `su -s /bin/sh martin -c 'PATH=/bin HOME=/tmp/nw NARWAL_ROOT=/tmp/nw/store /tmp/nw/narwal run --rm -u 4321 alpine id'`
     -> erwartet: Exit 125, Fehlermeldung nennt fehlendes `newuidmap`/`newgidmap` samt Paketnamen.

4. Fall `narwal-88t` als Root (unabhängig von narwal-91g):
   - Vorbereitung: `mkdir -p /tmp/t88 && echo geheim > /tmp/t88/secret && chown 1001:disk /tmp/t88/secret && chmod 0640 /tmp/t88/secret`
   - Befehl A (Root-Box):
     `/tmp/nw/narwal run --rm -v /tmp/t88:/m alpine sh -c 'grep ^Groups: /proc/self/status; cat /m/secret'`
     -> erwartet: `Groups:` ohne `65534`, `cat: can't open '/m/secret': Permission denied`, Exit 1.
   - Befehl B (mit expliziter Gruppe):
     `/tmp/nw/narwal run --rm -u 1000:disk -v /tmp/t88:/m alpine cat /m/secret`
     -> erwartet: `geheim`, Exit 0.

## 7. Was ich nicht gelesen habe und warum es wichtig sein könnte

- internal/narwal/box.go (nur Existenz gesehen): enthält `runRm` und `runStop`. Relevant für narwal-91g, falls `narwal rm` ein Box-Verzeichnis mit Sub-ID-eigenen Unterverzeichnissen in `upper/` entfernen muss.
- internal/narwal/build.go (nur Treffer zu `launch` und `User:` gesucht, nicht ganz gelesen): enthält das Zusammenführen und Aufräumen von `upper/` nach `RUN`-Schritten. Wenn `narwal build` künftig rootless mit `USER != 0` läuft, betrifft das Sub-ID-Aufräumproblem auch `build.go`.
- internal/narwal/compose_up.go (nur Treffer zu `launch` und `User:` gesucht): startet Dienste immer mit `boxnet` (Zeile 372), was ohnehin root verlangt (run.go:167-170); für narwal-91g daher nachrangig, für narwal-88t aber identisch über `launch()` abgedeckt.
- Host-Konfiguration außerhalb des Repos (`/etc/subuid`, `/etc/subgid`, `which newuidmap`, `nsenter --version`, `/root/akmesh` Landlock-Policy): wegen der Projektgrenze nicht gelesen. Die Angaben zum Host stützen sich auf die Messungen vom 07.12.2026 in `docs/measurements.md:989-1014` und `.beads/issues.jsonl:14,17`; die Landlock-Wechselwirkung (`PR_SET_NO_NEW_PRIVS` blockiert setuid `newuidmap`) ist als [H] aus der Linux-Kernel-Semantik abgeleitet und bei Bedarf mit `akmesh narwal` gegenzuprüfen.
