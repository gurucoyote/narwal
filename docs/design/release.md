# Release-Nummern

narwal ist vor 1.0 und sagt das auch. Die Nummer, die ein Binary meldet, ist die
Nummer des Baums, aus dem es stammt:

    $ narwal version
    narwal v0.1.0

Ein Bau ohne Nummer meldet `dev`; ein Binary aus einer Arbeitskopie ist damit
nicht mit einem Release zu verwechseln.

## Das Schema

`vMAJOR.MINOR.PATCH`, jedes Release in git getaggt (`git tag -a v0.1.0 -m ...`).

Solange MAJOR 0 ist:

- MINOR steigt, wenn ein Nutzer einen Unterschied sieht: ein Befehl kommt oder
  geht, ein Flag aendert seine Bedeutung, eine dokumentierte Ausgabe aendert
  sich. Ein neuer Befehl zaehlt auch dann, wenn nichts bricht, weil die
  Befehlsliste das Produkt ist.
- PATCH ist alles andere, was ausgeliefert wird: Fehlerbehebungen, Doku, Tests,
  Bauaenderungen, Korrekturen an Messungen. Ein Patch-Release darf die
  Befehlsliste nicht veraendern.
- MAJOR bleibt 0, bis die Befehlsliste einen ganzen Abschnitt ohne Entfernung
  ueberstanden hat. Dann heisst 1.0: die Liste darf wachsen, aber ein Name, der
  existiert, bleibt gueltig.

Nach 1.0 gilt die uebliche Regel: MAJOR fuer Entfernungen oder geaenderte
Bedeutung, MINOR fuer Zusaetze, PATCH fuer Fehler.

## Wo die Nummer steht

Einmal, im Tag. Es gibt keine zweite Versionsdatei:

- `internal/version.Version` ist leer; der Bau setzt sie per Linker-Flag:

      go build -ldflags "-X github.com/gurucoyote/narwal/internal/version.Version=v0.1.0" \
          -o bin/narwal ./cmd/narwal

- Ein Bau ohne das Flag liest die Modulversion aus den Build-Informationen. Das
  ist der Fall bei `go install github.com/gurucoyote/narwal/cmd/narwal@v0.1.0`:
  Go traegt die Tag-Nummer in das Modul ein, narwal meldet sie mit.
- Arbeitskopie, `go install ...@latest` von einem lokalen Pfad und alles ohne
  Tag melden `dev`.

Die Tag-Nachricht nennt in einer Zeile das Release und darunter die
nutzersichtbaren Aenderungen, samt dem Befehl, der jede geaenderte Zahl belegt.

## Einbettung in akmesh

akmesh baut narwals Code in seine eigenen Binaries. Dort ist die richtige Nummer
die von akmesh, und sie kommt ueber dasselbe Flag:

    -X github.com/gurucoyote/narwal/internal/version.Version=$AKMESH_VERSION

Ohne das Flag meldet `akmesh narwal version` den Arbeitsstand (`dev`) - ehrlich,
aber nicht das, was ein Release-Binary sagen soll.

## Signaturen

Die Archive werden von `SHA256SUMS` begleitet, und `SHA256SUMS` trägt eine
Signatur: `SHA256SUMS.sig`. Eine Prüfsumme schützt gegen einen kaputten
Download, nicht gegen einen, der seine eigene Prüfsumme mitliefert - die
Signatur schließt das.

- Signiert wird mit OpenSSH (`ssh-keygen -Y sign -n narwal`), nicht mit
  minisign: das minisign der Paketquellen (0.12) kann die Schlüssel von 2.x
  nicht prüfen, OpenSSH liegt auf jedem Runner.
- Der öffentliche Schlüssel steht in `docs/release-allowed-signers`, die
  Identität ist `narwal-release`. Prüfen:

      ssh-keygen -Y verify -f docs/release-allowed-signers \
        -I narwal-release -n narwal -s SHA256SUMS.sig < SHA256SUMS

- Der private Schlüssel liegt als Repository-Secret `NARWAL_SIGNING_KEY`
  (gesetzt am 08.12.2026, zusätzlich als Kopie unter
  `/root/.config/narwal/release_ed25519`). Er hat keine Passphrase, weil er nur
  in der CI benutzt wird.
- Fehlt das Secret, geht das Release ohne Signatur hinaus und der Workflow sagt
  es als Warnung; es behauptet nie, signiert zu sein.
- Wechsel: neuen Schlüssel erzeugen, `docs/release-allowed-signers` ersetzen,
  Secret neu setzen. Ab dem nächsten Tag gilt nur der neue; alte Signaturen
  prüfen dann nur noch mit dem alten Eintrag.

## Read before upgrading

Wenn ein Release etwas anders macht als das davor, beginnt die Tag-Nachricht mit
diesem Abschnitt, eine Zeile je Änderung:

    Read before upgrading - one default changes:
    - `narwal run` nimmt keep-id von selbst, sobald Image-USER oder -u eine id
      ungleich 0 nennt. Skripte, die den alten Exit 125 erwarten, nehmen
      `--userns=fail`. (v0.1.4)

Jede Zeile nennt den neuen Wert, was er für Skripte bedeutet und den Weg zurück.
Ein Muster dafür liefert kern, das seine Änderungen seit 0.56 genau so
ankündigt (siehe docs/kern-rueckschluss.md). Ein Patch-Release, das nur Fehler
behebt, braucht den Abschnitt nicht.

## Was ein Release ist

Ein Tag, kein Branch: `git tag -a vX.Y.Z -m "..."` auf einem sauberen Baum,
nachdem `go test ./...` gruen ist. Der Push des Tags ist ein eigener Schritt und
wartet auf Martins Wort; er startet die CI, und die prueft damit einen ganzen
Abschnitt statt jedes Commit.

Zwei Bauten desselben Tags koennen sich byteweise unterscheiden (Toolchain,
Modul-Cache), in dem, was sie koennen, nicht. Fuer eine Support-Frage zuerst
nach `narwal version` fragen: das trennt Release von `dev`.

## Was der Workflow baut

`.github/workflows/release.yaml` startet bei jedem Tag `v*`; fuer ein Tag, dessen
Push-Event verloren ging (verschobenes Tag, Neustart nach Fehler), nimmt
`workflow_dispatch` den Tag-Namen als Eingabe. Drei Stufen:

- `check`: gofmt, vet, ein Cross-Bau fuer Windows und `go test -count=1 ./...`.
  Faellt eine Pruefung, wird nichts paketiert.
- `build`: je Ziel ein Archiv, gebaut und geprueft von
  `scripts/package-release.sh`.
- `publish`: die Archive einsammeln, `SHA256SUMS` schreiben,
  `gh release create --generate-notes` mit Archiven und Checksumme.

Die Archive:

    narwal-v0.1.0-linux-amd64.tar.gz    narwal, LICENSE, README.md, NOTICE
    narwal-v0.1.0-linux-arm64.tar.gz    dasselbe, arm64
    narwal-v0.1.0-windows-amd64.zip     narwal.exe mit eingebettetem WSL-Rootfs

Kein macOS. Boxen sind Linux-Namespaces, und auf macOS hat noch nie eine
gestartet; ein Download, den niemand probiert hat, ist schlechter als keiner.
Die Test-Workflow-Datei baut auf macOS weiter, damit ein Linux-only-Import
auffaellt - veroeffentlicht wird dort nichts.

Was der Workflow je Schnitt als Beleg prueft, statt es zu glauben:

- linux/amd64: das Binary im Archiv meldet `narwal $VERSION` und beantwortet
  `--help`.
- linux/arm64: `file` sagt `ARM aarch64` - auf einem amd64-Runner laesst sich
  arm64 nicht ausfuehren, also ist der Dateityp der Beleg.
- windows/amd64: `file` sagt `PE32+`, und die Build-Infos nennen
  `-tags=narwal_distro`; die Groesse zeigt, dass das Rootfs darin liegt.

Ein Paket von Hand, mit denselben Schritten wie die CI:

    ./scripts/package-release.sh v0.1.0 linux/amd64 /tmp/dist

