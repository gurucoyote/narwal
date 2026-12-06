## Gebaut am 02.12.2026 (dritte Runde)

- **`tag`**: zweiter Name fuer ein Bild. Die Daten bleiben einmal liegen; der
  neue Name bekommt ein Verzeichnis mit `alias`-Datei auf den Schluessel des
  Originals und einer eigenen `ref`-Zeile. Wichtig: JEDER Leser muss ueber
  `imageDirResolved` gehen (run, cp, save, images, imageIDOf), sonst sieht der
  neue Name leer aus. Beide Namen teilen sich die Image-ID, weil die ID nur aus
  dem Digest kommt - so wie bei Docker.
- **`inspect`**: ein JSON-Dokument je Box oder Bild, mit State (Status, Running,
  Pid, ExitCode), Config (Env, Cmd, WorkingDir, Hostname), Mounts und
  NetworkSettings.NetworkMode. Docker-Form, eingerueckt wie `docker inspect`.
- **`start`/`restart`**: aus der gespeicherten Spec neu starten. Ehrliche
  Semantik: eine Box ist ein Prozess, die Overlay-Schicht wird beim Ende nicht
  aufbewahrt - start legt also eine frische Schicht aus demselben Image an, mit
  denselben Mounts, Env, Hostname und Kommando, unter demselben Namen und
  derselben ID. restart stoppt vorher, wenn die Box laeuft. Ein Nebeneffekt des
  Umbaus: `run`, `start` und `restart` laufen alle durch `launchBox`, koennen
  also nicht auseinanderdriften.

## Gebaut am 02.12.2026 (zweite Runde)

- **`exec`**: `narwal exec [-i] [-e K=V] NAME CMD`. Die Umsetzung hat eine
  Kernel-Regel gekostet, die man kennen muss: `setns` auf einen Mount-Namespace
  scheitert mit EINVAL, wenn der Aufrufer seinen Dateisystem-Kontext mit anderen
  Threads teilt - und die Go-Laufzeit hat immer mehr als einen Thread. Gemessen:
  derselbe Deskriptor, dasselbe Kommando in python (single-threaded) gelingt, in
  Go nicht; ipc und uts schalten aus Go problemlos. Loesung: narwal uebergibt
  den Wechsel an util-linux `nsenter` (`-t PID -m -u -i -p`), wenn vorhanden.
  Ohne nsenter gibt es seit 06.12.2026 einen eigenen Weg (acmesh-yiqv,
  gemessen in docs/measurements.md): `unshare(CLONE_FS)`, dann setns fuer
  mnt, uts, ipc und pid, die Goroutine an den Thread gelockt, und das Kommando
  als Kind gestartet und abgewartet (setns auf den PID-Namespace wirkt nur auf
  Kinder). Damit gehen Dateibaum, Hostname, IPC und PID-Sicht auch ohne
  nsenter; die Namenssuche laeuft ueber den PATH der Box.
  Pruefbar: `exec` sieht in der Box PID 1 als eigenen Init und den Box-Hostnamen.
- **`load`**: docker-save-Archiv und OCI-Archiv, aus Datei oder stdin. Schichten
  laufen durch `extractLayer`, also mit Weissungen und Pfadpruefung. Beide
  Formate am Original geprueft: `docker save` und
  `podman save --format oci-archive` geladen, danach lief das Image.
- **`save`**: ein Layer mit dem ganzen Baum; `rootfs.diff_ids` und `history`
  werden darauf umgeschrieben, sonst verweigert ein Docker-Loader das Archiv
  (gemessen: "Some layer tarfiles are missing"). Danach laedt `docker load` die
  Datei. Ehrliche Grenze: die Schichtdigests sind nicht die des Originals, der
  Inhalt ist identisch.

## Was gebaut ist und was offen bleibt

Gebaut (Stand 03.12.2026): `pull`, `images`, `tag`, `inspect`, `save`, `load`,
`run`, `exec`, `ps`, `cp`, `logs`, `stop`, `start`, `restart`, `rm`, `version`.
Damit ist die Reihe aus der ersten Fassung dieses Dokuments abgearbeitet; offen
sind nur noch die Punkte, die ein eigenes Ticket haben:

- **Netz in drei Modi** (acmesh-f6iy, gebaut am 03.12.2026): `--net none`
  (eigenes Netz-Namespace, nur Loopback), `--net host` (gemeinsames
  Netz-Namespace, Sicht auf Host-localhost und fremde Ports, keine Grenze) und
  `--net boxnet`: eigene Bridge `nw<netz>` (Vorgabe `narwal0`, `10.42.0.0/16`,
  Gateway `10.42.0.1`), ein veth-Paar je Box, Adresse aus dem Netz, Namen fuer
  alle Boxen ueber eine je Box eingebundene `/etc/hosts`, `-p HOST:BOX[:tcp]`
  als eigener Weiterleiterprozess, der mit der Box endet. `net-init [--net NAME]
  [--subnet CIDR] [--egress]` legt die Bridge an (mit `--egress` zusaetzlich
  Weiterleitung und genau eine Masquerade-Regel) und lehnt ein Subnetz ab, das
  ein anderes Netz schon nutzt; `net-down` nimmt veths und Bridge weg,
  `network ls|create|rm` verwaltet die Netze, `run --network NAME` waehlt eins.
  Die Box-MAC ist aus Netz und Boxname abgeleitet und bleibt ueber einen
  Neustart gleich, sonst verlieren die ARP-Caches der anderen Boxen ihr Ziel.
  `boxnet` braucht root auf dem Host (Bridge und veth liegen im
  Host-Namespace); ohne root bleibt nur `none` oder `host`, und `-p` ist TCP
  auf 0.0.0.0.
  Entschieden am 03.12.2026 (Martin): Stufe 1 baut den klassischen Host-Weg
  (Bridge, veth, eine Masquerade-Regel), narwal laeuft dafuer als root. Der
  rootlose Ausgang per pasta ist eine eigene Option fuer Aufrufer ohne root
  und steht in acmesh-vapx; er ersetzt den Host-Weg nicht.
- `rmi` (Image aus dem Store entfernen), `top`, `port` - je nach Bedarf.
- `--net bridge` im Docker-Sinn bleibt der teure Teil und ist ohne Root nicht
  ehrlich zu haben (rootless-NAT, 1.000 bis 2.000 Zeilen).

Nicht geplant: `push`, `compose` (Stufe 2). `build` gibt es seit 04.12.2026 als Kern
(FROM, ARG, ENV, RUN, COPY, WORKDIR, CMD, ENTRYPOINT, EXPOSE, USER, LABEL; kein
Cache, kein Multi-Stage), siehe docs/measurements.md und Ticket acmesh-r6jt.

## Die Pruefsuite gegen Docker-Verhalten

`scripts/test-narwal-compat.sh` laeuft die gemeinsamen Befehle gegen narwal und
gegen die Referenz und vergleicht nur Felder, die beide gleich meinen:
Names, Image, State, ExitCode, ID-Laenge, und die JSON-Struktur (ein Objekt je
Zeile, alle Schluessel vorhanden). Nicht verglichen wird Klartextlayout, weil
Spaltenbreiten und Zeitangaben bei Docker selbst zwischen Versionen wandern.

Wenn auf dem Host kein `docker` liegt, meldet das Skript das und prueft nur die
Form von narwal (Schluessel vorhanden, JSON parsebar) statt zu scheitern.

Was die Compat-Suite nicht kann, pruefen die Go-Tests in `internal/narwal`: die
Batterie braucht eine Registry und eine laufende Box, also deckt sie tag,
inspect, start und restart nur im Netzbetrieb ab. Unabhaengig davon pinnt
`view_test.go` die Zusicherungen, die ein Agent parst: dass zwei Namen eine
Image-ID teilen, dass inspect einem Tag-Alias folgt, dass ein read-only-Mount
als `ro` gemeldet wird, dass der Exit-Code aus der Box-Datei in `Exited (N)`
steht, dass Groessen dezimal sind und dass ein unbekannter Netz-Modus mit Exit 2
und dem erlaubten Satz abgelehnt wird. Jede dieser Zeilen wurde per Sabotage rot
gesehen, nicht nur gruen.

## Das u-root-Erbe: gibt es dort schon eine Container-Runtime?

Geprueft am 02.12.2026 in `u-root/u-root`, Verzeichnislisten `cmds/core` und
`cmds/exp` ueber die GitHub-API (Stufe A fuer die Existenz der Befehle):

- **Keine Container-Runtime.** Kein Befehl zieht OCI-Images, keiner kennt
  Layer, keine Registry.
- Nah dran, aber anderes Ziel: `cmds/exp/pflask` startet ein Kommando in neuen
  Namespaces (Namensvetter von `nsenter`/`bwrap`, ohne Images).
  `cmds/core/bind`, `mount9p`, `chroot`, `init` sind die Bausteine, aus denen
  ein Runtime gebaut wird - nicht die Runtime.
- `github.com/u-root/cpu` (eigenes Repo) ist der Plan-9-`cpu`-Befehl in Go:
  es exportiert einen Namensraum per 9p ueber ssh. Fuer "Programm laeuft
  woanders, Dateien kommen von hier" ist das genau richtig; fuer "Image ziehen
  und starten" ist es nichts.
- `cmds/exp/syscallfilter` ist der Seccomp-Baustein, den narwal noch braucht.

Kurz: das u-root-Oekosystem liefert die Primaitive und ein sehr gutes
Namesraum-Werkzeug, aber keinen Docker-Ersatz. narwal fuellt genau die Luecke
zwischen "Image" und "diese Primaitive".

## Windows: der Aufruf geht in die WSL-Distribution (Ticket acmesh-4uu2)

narwal fehlt im Windows-Binary nicht aus Versehen: jede Datei in
`internal/narwal` ist auf Linux gebaut, weil mount, overlayfs, netlink und
nsenter dort fehlen, und `scripts/build-bb.sh` haengt `narwal` nur fuer
`GOOS=linux` an die Befehlsliste. Eine Portierung nach Windows gibt es also
nicht, und sie ist auch nicht das Ziel.

Stattdessen reicht `akmesh.exe` die Linux-Namen an eine ausdruecklich genannte
WSL-Distribution weiter (`wsl.exe -d <distro> -u root -- /bin/akmesh narwal
...`), so wie kiri und kern es auf Windows machen: Windows-CLI vorn, Linux
hinten. Entschieden von Martin am 03.12.2026, einschliesslich: narwal darf in
der Distribution als root laufen, womit boxnet und `-p` ohne Sonderweg gehen.

Offen und im Ticket benannt: interaktives PTY (`run -it`, `exec -it`), die
Windows-zu-Linux-Pfaduebersetzung fuer `-v` und `cp`, die Erreichbarkeit von
`-p`-Ports ueber WSL2s localhost forwarding (ungemessen), und die
Versionsgleichheit zwischen `akmesh.exe` und dem `akmesh` in der Distribution.
Nicht Teil des Tickets ist das Einrichten einer Distribution: das waere ein
Registry-Eintrag und damit die Host-Spur, die das Projekt vermeidet.
