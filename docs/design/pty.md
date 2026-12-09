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

- `run -t` (Vordergrund): PTY im Aufrufer oeffnen, Slave als 0/1/2 an den
  Init-Aufruf geben, Master mit stdin/stdout des Aufrufers verbinden, Host
  roh schalten (mit `defer` zurueck), Groesse setzen und bei SIGWINCH
  nachziehen. Der Log-Datei weiter mitschreiben (`io.MultiWriter` auf der
  Master-Leseseite), damit `narwal logs` nicht leer wird.
- `run -d -t`: Docker haelt den Master und macht ihn mit `attach` erreichbar.
  narwal hat kein `attach`; ohne Daemon muesste der Init den Master ueber einen
  Socket im boxDir anbieten. Fuer den ersten Schritt: `-d` und `-t` zusammen mit
  einem Satz ablehnen, statt still einen pty ohne Leser zu hinterlassen.
- `exec -t`: derselbe Bau im Aufrufer; der Slave geht als geerbte FDs in den
  Re-Exec-Helfer, der die Namespaces betritt, `runChild` setzt `Setsid`/`Setctty`
  auf dem Kind. Damit ist der Weg ueber `exec` der billigste: er braucht weder
  Pivot noch Init-Aenderung.
- `-t` ohne echtes Terminal auf stdin (Pipe, Datei, Agent): wie Docker mit
  "the input device is not a TTY" mit Exit 1 ablehnen. Ein pty ohne Leser ist
  ein haengendes Programm, kein Feature.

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

`tty: true` und `stdin_open: true` sind heute unbekannte Felder und werden vom
strengen Leser abgelehnt. Mit dem Feature werden zwei Felder im
`composeService` daraus, die in `runSpec` landen; `tty: true` bei `-d` faellt
unter dieselbe Ablehnung wie `run -d -t`.

## Windows

Heute lehnt `internal/wslrun` `-t`/`-it` mit einem Satz ab, weil ungemessen.
Der Bau dort ist eine Weiterreichung: `cmd/narwal` ruft `wsl.Run`, das
`wsl.exe -d DISTRO -u root --exec /bin/narwal ...` startet. Zwei Dinge sind zu
klaeren:

1. `wsl.exe` gibt der Distribution nur dann ein pty, wenn es selbst an einer
   Windows-Konsole haengt. `wsl.run` haengt aber `decodeWriter` zwischen
   Prozess und Aufrufer (UTF-8 nach Konsolencodepage), also ist stdout ein
   Rohr - und damit bekommt die Linux-Seite kein Terminal. Fuer `-t` muss der
   Aufruf die echten Konsolen-Handles durchreichen (kein decodeWriter, `Stdin`
   und `Stdout` direkt), sonst bleibt es beim Rohr.
2. Ohne decodeWriter kommt UTF-8 ungefiltert an; ob die Windows-Konsole das
   richtig zeigt, haengt an der Codepage (`SetConsoleOutputCP(65001)` bzw.
   `chcp 65001`).

UNGEMESSEN: ob `wsl.exe` bei durchgereichten Handles wirklich ein pty
allokiert und wie es sich mit `--exec` verhaelt. Zwei billige Proben davor:
`wsl.exe -d DISTRO --exec /bin/busybox sh -c 'test -t 0 && echo ja || echo nein'`
aus cmd.exe bzw. Windows Terminal, einmal mit Umleitung, einmal ohne. Faellt die
Antwort "nein" aus, bleibt nur ConPTY im Windows-Prozess (Pseudoconsole,
`CreatePseudoConsole` und die beiden Pipes) - das ist ein eigenes Stueck Arbeit
und waere fuer den ersten Schritt nicht noetig, solange die Linux-Seite steht
und Windows ehrlich ablehnt.

## Aufwand, grob

- PTY oeffnen, roh schalten, kopieren, Groesse: 0,5 Tage (mit Tests ohne Box).
- `run -t` inklusive Init-Aenderung und Ablehnung von `-d -t`: 0,5 Tage.
- `exec -t`: 0,25 Tage, weil der Helfer schon existiert.
- API `exec` mit `Tty` und `ConsoleSize`: 0,5 Tage.
- compose `tty`/`stdin_open`: 0,25 Tage.
- Windows: Probe 0,25 Tage; durchgereichte Handles weitere 0,25; ConPTY, falls
  noetig, 1-2 Tage.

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
