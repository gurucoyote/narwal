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

## Was ein Release ist

Ein Tag, kein Branch: `git tag -a vX.Y.Z -m "..."` auf einem sauberen Baum,
nachdem `go test ./...` gruen ist. Der Push des Tags ist ein eigener Schritt und
wartet auf Martins Wort; er startet die CI, und die prueft damit einen ganzen
Abschnitt statt jedes Commit.

Zwei Bauten desselben Tags koennen sich byteweise unterscheiden (Toolchain,
Modul-Cache), in dem, was sie koennen, nicht. Fuer eine Support-Frage zuerst
nach `narwal version` fragen: das trennt Release von `dev`.
