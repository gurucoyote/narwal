# PTY in narwal: was -t/-i braucht

Recherche 09.12.2026, ohne Umsetzung. Grundlage: Ticket narwal-bay (gemessen:
`test -t 0` sagt nein, `/dev/tty` existiert als Geraeteknoten, `write` darauf
scheitert mit ENXIO). Dieses Blatt sammelt, was ein Terminal in der Box
technisch verlangt, wie es hier hineinpasst und was auf Windows zu klaeren ist.

## Was ein PTY verlangt

1. Ein Paar aus Master und Slave (`/dev/ptmx` oeffnen, `TIOCSPTLCK` entsperren,
   `TIOCGPTN` liefert die Nummer, Slave ist `/dev/pts/N`).
2. Der Slave als 0/1/2 des Programms in der Box. Dann sagt `test -t 0` ja, und
   `readline` bekommt Zeilenbearbeitung, weil die Terminal-Zeile im Slave steckt.
3. Ein kontrollierendes Terminal fuer `/dev/tty`: das Programm muss
   Sitzungsfuehrer sein (`setsid`) und den Slave als ctty setzen (`TIOCSCTTY`,
   in Go `SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}`). Ohne das ist
   `/dev/tty` weiter ENXIO.
4. Der Aufrufer muss lesen/schreiben koennen, ohne dass seine eigene Shell
   dazwischenfunkt: der Host-Terminal wird roh geschaltet (ECHO und ICANON aus),
   sonst echoet der Host doppelt und Strg-C toetet narwal statt der Box.
5. Groesse: beim Start `TIOCGWINSZ` auf dem Host an den Master, und bei
   `SIGWINCH` erneut. Sonst stimmt nach dem ersten Resize weder Umbruch noch
   Cursorposition.

Strg-C braucht keinen eigenen Weg: im Rohmodus geht `0x03` als Byte durch den
Master in die Box, deren Zeilendisziplin daraus SIGINT an die Vordergrundgruppe
macht. Voraussetzung ist Punkt 3.

## Linux: was hier schon da ist

- `golang.org/x/sys` liegt bereits im go.mod und hat alles Noetige:
  `IoctlSetPointerInt`, `IoctlGetInt`, `IoctlGetWinsize`, `IoctlSetWinsize`,
  `IoctlGetTermios`, `IoctlSetTermios`, `TIOCSCTTY`, `TIOCGPTN`, `TIOCSPTLCK`.
  Eine neue Abhaengigkeit (`creack/pty`, `x/term`) ist nicht noetig; das oeffnen
  sind rund 60 Zeilen, testbar ohne Box.
- `/dev/pts` haengt in der Box schon als eigenes devpts
  (`newinstance,ptmxmode=0666,mode=0620`, `run.go`), also funktioniert ein
  spaeteres `openpty` auch fuer tmux oder ssh in der Box.
- Der Programmlauf ist ein Kind des Init (`run.go:715`), mit `Setpgid: true` und
  geerbten FDs. Fuer `-t` werden dort aus `Setpgid` die zwei Felder
  `Setsid`/`Setctty`/`Ctty: 0` (beides zusammen geht nicht: `setsid` macht den
  Prozess schon zum Gruppenfuehrer). Die geerbten FDs bleiben ueber Pivot und
  devtmpfs hinweg gueltig, weil FDs den Mount-Namespace ueberleben.
- `exec` startet das Kommando ebenfalls als Kind (`exec.go`, `runChild`) und
  reicht heute schon SIGWINCH an das Kind weiter; mit `-t` wird daraus ein
  `TIOCSWINSZ` auf dem Master. `-i` wird heute geparst und dann verworfen
  (`_ = interactive`): stdin geht ohnehin immer durch, `-i` allein aendert also
  nichts - das ist bei Docker genauso, solange kein `-t` dabei ist.

## Was je Befehl entsteht

- `run -t` (Vordergrund): der Aufrufer oeffnet das Paar NICHT - er schaltet nur
  sein eigenes Terminal roh, meldet ihm die Groesse ueber ein Rohr und haengt
  den Init an seine stdio. Der Init oeffnet das pty nach dem Pivot in der Box,
  gibt den Slave dem Programm mit `Setsid`/`Setctty` und reicht den Master ueber
  die Rohre an den Aufrufer durch (Begruendung im naechsten Abschnitt).

- `run -d -t`: Docker haelt den Master und macht ihn mit `attach` erreichbar.
  narwal hat kein `attach`; ohne Daemon muesste der Init den Master ueber einen
  Socket im boxDir anbieten. Fuer den ersten Schritt: `-d` und `-t` zusammen mit
  einem Satz ablehnen, statt still einen pty ohne Leser zu hinterlassen.
- `exec -t`: derselbe Bau in der Box. Mit -t laeuft der Befehl unter narwal
  selbst in der Box (der nsenter-Pfad kann nicht relayen, weil er den Prozess
  ersetzt), der Helfer oeffnet das pty, setzt `Setsid`/`Setctty` auf dem Kind und
  reicht den Master ueber seine stdio durch; Groessen kommen ueber fd 3 (der
  Aufrufer haengt ein Rohr als `ExtraFiles` an).
- `-t` ohne echtes Terminal auf stdin (Pipe, Datei, Agent): wie Docker mit
  "the input device is not a TTY" mit Exit 1 ablehnen. Ein pty ohne Leser ist
  ein haengendes Programm, kein Feature.

## Gemessen 10.12.2026: das Terminal gehoert in die Box

Die erste Fassung oeffnete das pty auf dem Host und gab den Slave als 0/1/2 an
den Init. Ergebnis im Box-Lauf: `test -t 0` ja, `test -t 1` ja,
`echo hi > /dev/tty` ging, aber `tty` sagte "not a tty" und `ls /dev/pts` fand
nichts. Zwei Ursachen:

- Der tmpfs auf `/dev` deckt das vorher angelegte `dev/pts`-Verzeichnis zu, der
  devpts-Mount lief deshalb ins Leere - und der Fehler wurde verworfen
  ("convenience, not a requirement"). Die Box hatte also gar kein /dev/pts.
- Selbst mit devpts: eine Box bekommt `newinstance`, sieht also die Knoten der
  Host-Instanz nicht. Ein Host-pty ist in der Box ein Geraet ohne Namen.

Seitdem gilt: das Paar entsteht nach dem Pivot in der Box, der Init haelt den
Master und reicht ihn ueber die Rohre durch, die er vom Aufrufer ohnehin hat
(stdin/stdout mit `io.MultiWriter` auf das Log). Groessen kommen als vier Bytes
ueber ein drittes Rohr (`ExtraFiles`, fd 3), beim Start und bei jedem SIGWINCH.
Damit ist `tty` `/dev/pts/0`, `stty size` stimmt, und die Sitzung landet im Log,
weil der Aufrufer seinen `MultiWriter` behaelt.

Die verworfene Alternative: devpts ohne `newinstance` mounten. Dann sieht die
Box die Host-ptys - auch die des Aufrufers selbst - und koennte in ein fremdes
Terminal schreiben. Das ist genau die Isolation, die eine Box verspricht.

Der Umweg ueber SCM_RIGHTS (Master-FD aus der Box heraustragen) waere gleich
viel Arbeit und haette keinen Vorteil; der Relay ist ausserdem das Stueck, das
`attach` spaeter braucht, wo das andere Ende ein Socket ist.

## Fallstricke

- Rohmodus muss auch bei Panik, Signal und Fehler zurueckgesetzt werden, sonst
  bleibt die Shell des Aufrufers kaputt (kein Echo, keine Zeilenbearbeitung).
- Vordergrundgruppe: nach `TIOCSCTTY` muss die Gruppe des Programms die
  Vordergrundgruppe sein (`tcsetpgrp`), sonst kommt SIGINT nicht an.
- Job control (`sh -i`, `vim`, `less`): braucht ctty plus Vordergrundgruppe;
  das ist der eigentliche Test, nicht `test -t 0`.
- Der Init darf mit `-t` nicht selbst von stdin lesen und nicht auf SIGINT
  reagieren wie heute (er reicht Signale an das Programm weiter, das ist mit
  pty doppelt); im Rohmodus kommt auf dem Host ohnehin kein SIGINT mehr an.
- Ausgabe: mit pty sind stdout und stderr ein Kanal. Das ist Dockers Verhalten
  und muss dokumentiert werden, weil `narwal logs` sonst ploetzlich gemischt
  ist.
- Zeilenende: ein pty uebersetzt `\n` in `\r\n` (ONLCR). Wer `run -t` mit
  Umleitung in eine Datei vergleicht, sieht andere Bytes - kein Fehler.

## Docker-API

- `POST /containers/create` mit `"Tty": true` wird heute mit einem Satz
  abgelehnt (`api_lifecycle.go`: "narwal does not allocate a TTY"). Mit dem
  Feature wird daraus: PTY im Init, Master bleibt im Box-Verzeichnis (oder der
  Create lehnt weiter ab, solange es kein attach gibt).
- `POST /exec/{id}/start` mit `"Tty": true` ist der lohnende Fall: der Server
  hijackt den Stream bereits, der Master wird einfach an den Socket gehaengt;
  `DetachKeys`, `ConsoleSize` im Start-Body gehoeren dazu.

## Compose

`tty: true` und `stdin_open: true` sind Felder im `composeService` und landen
als `Tty` und `Stdin` im `runSpec`; ein Dienst ist damit anhaengbar. `tty: true`
wurde bis zum Bau von attach abgelehnt, weil ein Terminal ohne Leser blockierte -
das Argument ist mit dem Socket hinfaellig, und der Dienst schreibt ohnehin ins
Log.

## Das Rad ist schon erfunden

Zwei eigene Projekte haben die Bausteine, geprueft 09.12.2026:

- `/root/suntoad/cmd/st/pty_linux.go` (172 Zeilen, nur `syscall`, keine
  Fremdbibliothek): `openPTY` (ptmx, TIOCSPTLCK, TIOCGPTN), `setWindow`
  (TIOCSWINSZ), `quietSlave` (Termios ECHO aus), und `shellSysProcAttr(ctty)`
  als `Setsid`/`Setctty`/`Ctty`. Der Kommentar dort nennt die Falle, die auch
  narwal treffen wird: `Ctty` zaehlt in den FDs des Kindes, nicht in denen des
  Aufrufers. Genau diese Datei ist der Bauplan fuer den Linux-Kern; uebernehmen
  statt neu erfinden (beides eigene Projekte).
- `/root/suntoad/cmd/st/pty_windows.go` (525 Zeilen, nur `x/sys/windows`):
  eine laufende ConPTY ohne Bibliothek (`CreatePseudoConsole`,
  `ResizePseudoConsole`, eigenes `CreateProcessW`), mit drei teuer erkauften
  Lehren im Kopfkommentar: das Pseudokonsolen-Attribut nimmt das Handle selbst
  (nicht den Zeiger), `CreateProcessW` muss direkt gerufen werden (Go setzt
  `cb` sonst auf die Groesse von STARTUPINFO, dann faellt die Attributliste
  weg), und das Kind darf die Standard-Handles des Aufrufers nicht erben
  (STARTF_USESTDHANDLES mit INVALID_HANDLE_VALUE, `bInheritHandles` false).
  Dazu `scripts/winrun.sh` (Programm in den Windows-Temp-Ordner, per cmd.exe
  starten, Bericht von der Platte lesen) und `pty_windows_test.go`.
- `/root/remu`: die Anschlussseite. `internal/session/attach.go` macht
  `term.MakeRaw` auf stdin und stellt es mit defer zurueck, pollt die Groesse
  und schickt nur Aenderungen (sonst tausende resize-Ereignisse), und
  `planning/windows-port.md` haelt fest, dass Go kein `PseudoConsole`-Feld in
  `SysProcAttr` hat - dieselbe Erkenntnis wie in suntoads Windows-Datei.

Fuer narwal heisst das: Linux aus suntoads Linux-Datei, Rohmodus und
Groessenweitergabe aus remus attach. ConPTY braucht narwal selbst dann nicht,
wenn es je einen Windows-seitigen Terminalweg gibt - die Vorlage liegt fertig
in suntoad.

## Windows

Heute lehnt `internal/wslrun` `-t`/`-it` mit einem Satz ab, weil ungemessen.
Der Bau dort ist eine Weiterreichung: `cmd/narwal` ruft `wsl.Run`, das
`wsl.exe -d DISTRO -u root --exec /bin/narwal ...` startet.

GEMESSEN am 09.12.2026 (eigene Probe, GOOS=windows, per `start /wait` in einer
echten Konsole gestartet; die Linux-Seite schrieb ihre Antwort ueber drvfs weg,
damit wsl.exe' eigene Ausgabe nichts verfaelscht):

| Aufruf | test -t 0 | test -t 1 | /dev/tty |
| --- | --- | --- | --- |
| Konsolen-Handles durchgereicht | ja | ja | offen |
| Rohre (wie heute via decodeWriter) | nein | nein | offen |
| nur stdin Konsole | ja | nein | offen |

Damit ist die offene Frage beantwortet: wsl.exe gibt der Distribution ein pty,
sobald der Aufruf an einer Konsole haengt, und zwar vollstaendig, wenn stdin und
stdout die Konsolen-Handles sind. Interessant und wichtig: `/dev/tty` ist auch
ohne tty auf 0/1 offen - wsl.exe legt immer ein pty an; nur die Standard-FDs
sind dann Rohre. `test -t 0` ist also der ehrliche Test, nicht `/dev/tty`.

Umgesetzt in `internal/wsl` und `internal/wslrun`:

1. `wsl.RunTTY` ist `Run` ohne `decodeWriter`: die echten Handles gehen an
   `exec.Command`, damit wsl.exe eine Konsole sieht. `Run` selbst behaelt die
   Dekodierung fuer alle anderen Aufrufe (dort ist die Ausgabe UTF-16 oder
   UTF-8, je nachdem, ob wsl.exe selbst spricht).
2. Die Codepage wird bei `-t` auf UTF-8 gesetzt (`SetConsoleOutputCP` und
   `SetConsoleCP`, `internal/wsl/console_windows.go`), best effort: ohne
   Dekodierung kaemen Umlaute sonst in der alten Codepage an. UNGEMESSEN bleibt,
   ob Windows Terminal das auch ohne den Aufruf richtig macht.
3. `wantsTTY` sieht nur `run` und `exec` an (`build -t` ist ein Tag); ohne
   Terminal auf stdin kommt Dockers Satz und Exit 1 - dieselbe Regel wie auf
   Linux.
4. Der Windows-Shim weiss sonst nichts: das PTY lebt in der Distribution, die
   Linux-Seite macht Rohmodus, Groesse und Signale.

GEMESSEN 10.12.2026 am gebauten narwal.exe in einer Konsole: `exec -t` wird nicht
mehr abgelehnt, sondern erreicht WSL (Meldung: keine narwal-Distribution);
`echo x | narwal.exe exec -t` gibt Dockers Satz mit Exit 1.

EBENFALLS GEMESSEN, 10.12.2026, mit einer registrierten Distribution
(`wsl-init --name narwal`, mit Freigabe angelegt): `run -t` in der Box sieht
stdin und stdout als tty, `/dev/pts/0`, Groesse 37x133 wie das Windows-Fenster;
`run -d -t` bleibt oben; `attach` in einem Konsolenfenster nimmt Tasten an
(`stty size` -> 37x133, `echo` -> Ausgabe), Strg-P Strg-Q loest ab und die Box
laeuft weiter; `exec -t` gibt ein zweites pty (`/dev/pts/1`) in derselben Groesse.
Damit ist der Windows-Weg von der Konsole bis in die Box geschlossen.

UNGEMESSEN bleibt nur, ob die Weiterreichung durch zwei Schichten (narwal.exe ->
wsl.exe) unter Windows Terminal genau dasselbe tut wie unter conhost: die Probe
lief in einer Konsole, die `cmd.exe /c start` geoeffnet hat. Windows Terminal
gibt ein ConPTY als Konsole, das sollte fuer wsl.exe dasselbe sein, ist aber
nicht gemessen.

## Aufwand, grob

- PTY oeffnen, roh schalten, kopieren, Groesse: 0,5 Tage (mit Tests ohne Box),
  zu zwei Dritteln Abschreiben aus suntoads `pty_linux.go`.
- `run -t` inklusive Init-Aenderung und Ablehnung von `-d -t`: 0,5 Tage.
- `exec -t`: 0,25 Tage, weil der Helfer schon existiert.
- API `exec` mit `Tty` und `ConsoleSize`: 0,5 Tage.
- compose `tty`/`stdin_open`: 0,25 Tage.
- Windows: Probe erledigt (0). Handles durchreichen plus Codepage 0,25 Tage,
  Windows-Terminal-Probe 0,1. ConPTY entfaellt, solange der Weg ueber wsl.exe
  traegt; die Vorlage liegt in suntoad, falls nicht.

## Abnahme

- `narwal run -t alpine sh -c 'test -t 0'` -> ja; `echo hi > /dev/tty` geht.
- `narwal run -t alpine sh -i`: Zeilenbearbeitung, Strg-C bricht den
  Vordergrundprozess ab, nicht narwal, und narwal laeuft danach mit
  zurueckgesetztem Terminal weiter.
- Groesse: Programm druckt `stty size`, Fenster vorher und nachher aendern;
  beide Werte stimmen.
- `narwal exec -t NAME sh` in einer laufenden Box: dasselbe.
- Gegenprobe ohne `-t`: unveraendert kein TTY, `narwal logs` unveraendert.
- `-t` mit Pipe auf stdin: Exit 1 mit Dockers Satz.

## attach: gebaut 10.12.2026

`narwal attach NAME` haengt das eigene Terminal an eine laufende Box, die mit
`-d -t` gestartet wurde. Der Bau folgt kern (Rust, `/root/3rd/kern`,
`crates/kern-cli/src/attach.rs`) und podman (`/root/3rd/podman`, das Dockers
Satz aus `moby/term` nimmt), nicht einer eigenen Erfindung:

- Der Host legt den Unix-Socket `<boxDir>/console.sock` an und reicht ihn dem
  Init als fd 3 durch. Der Ticket-Vorschlag, im Innern ueber einen Verzeichnis-fd
  zu binden, entfaellt damit: ein Unix-Socket ist eine Datei, der Namensraum
  spielt keine Rolle, und der Pfad, den der Client waehlt, gehoert ohnehin narwal.
- Der Init nimmt an, haelt den pty-Master (schon seit `run -t`) und schickt alles,
  was das Programm schreibt, an das Log UND an jeden Anhaenger. `narwal logs`
  bleibt der Bericht, auch ohne Anhaenger.
- Ein Kanal, ein Format in Richtung Box: Typ 0 ist Tippen (16 Bit Laenge, dann
  Bytes), Typ 1 ist die Groesse (4 Byte, rows dann cols). Die Gegenrichtung ist
  der rohe Terminalstrom, wie Dockers tty. Zwei getrennte Rohre waeren mehr
  Arbeit und keine bessere Sache.
- Mehrere Anhaenger sind erlaubt (kern: bis 16, docker: beliebig viele); alle
  sehen dieselbe Ausgabe, ihr Tippen landet auf demselben Terminal.
- Der Socket prueft die Peer-UID (SO_PEERCRED, wie kern): der 0600-Socket in
  einem 0700-Verzeichnis ist die erste Sperre, nicht die einzige.
- Abloesen mit Strg-P Strg-Q gibt Dockers Wortlaut aus ("read escape sequence",
  aus `moby/term`, EscapeError) und endet mit 1 - von kern an Docker 29.1.3
  gemessen. Endet die Box waehrend des Anhaengens, endet attach mit dem Code der
  Box (Docker-Verhalten).
- Der Socket geht mit dem Prozess: ein sauber endender Init raeumt ihn per
  Unlinkat durch einen vor dem Pivot geoeffneten Verzeichnis-fd weg. Ein per
  stop getoeteter Init schafft das nicht (kern hat dasselbe gemessen und nimmt
  einen Broker, der den Supervisor ueberlebt); hier raeumt `stop` auf, weil dort
  der Host noch lebt. Ohne das faende ein Neustart einen toten Socket.

Was attach nicht tut, und das sagt es auch:

- Eine Box ohne `-t` hat kein Terminal; ihre Ausgabe steht schon im Log, und
  Docker wuerde hier genau diesen Strom zeigen. Satz statt stiller Fehlschlag.
- Eine Box, die im Vordergrund mit `-t` laeuft, hat ein Terminal, aber der
  startende narwal haelt es; ein zweiter Leser waere eine Luege.
- `-d -i` ohne `-t` ist gebaut (narwal-668, 10.12.2026): die Box bekommt eine
  Pipe auf stdin, der Init schreibt hinein, was ein Client sendet, und attach
  liest die Ausgabe aus dem Log ab der Endposition - kerns feinerer Schnitt,
  ohne pty. Der Anhaenger schaltet cbreak (-ICANON, -IXON): das Terminal echot
  weiter, jedes Byte geht sofort durch, und das Abloese-Paar kommt an (im
  Kochmodus frisst die Zeilenregel ^Q). `stdin_open: true` in compose setzt
  dasselbe Feld, ein Dienst ist damit anhaengbar.
