# Auftrag an den Planner: Alltagstauglichkeit von narwal pruefen

Stand 06.12.2026. Dieses Dokument ist der Auftrag. Du erbst keinen Gespraechsverlauf,
alles Noetige steht hier.

## Ziel in einem Satz

Pruefe dieses Repository (/root/narwal, oeffentliches Go-Projekt "narwal": OCI-Images
als kurzlebige Boxen ohne Daemon, in einem statischen Binary) auf Alltagstauglichkeit,
Fallstricke, Bugs und Sicherheitsluecken - und liefere je Befund eine Empfehlung zum Fix.

## Was du darfst

- Lesen: der ganze Projektbaum. Sehen, was du sehen willst.
- Befehle: `go build ./...`, `go vet ./...`, `go list`, `go doc`, `go test ./...`,
  `gofmt -l`, `gofmt -d`, `git log/show/diff/blame`, die normalen Lesebefehle.
  `go test` ist fuer diesen Lauf freigegeben. Kein `go mod tidy`, kein `go get`,
  keine Ketten, keine Umleitung, kein `cd`.
- Schreiben: nur `planner-recommendations.md` und Dateien unter `plans/`.
  Kein Code, kein Test, keine Doku aendern.

## Was schon gemessen ist - bitte als Startpunkt nehmen, nicht neu messen

- Lizenz BSD-3-Clause, NOTICE vorhanden, CI (gofmt, vet, build, test) gruen auf
  ubuntu und macos.
- `go test ./...` laeuft in unter einer Sekunde durch; die Tests in
  internal/narwal/*_test.go sind Parser- und Unit-Tests und starten KEINE Boxen.
- `--net pasta` ist am laufenden Binary belegt: eigene netns, DNS und HTTP gehen,
  `-p` wird zu `pasta -t`, keine Host-Regel, ohne pasta Exit 1 mit Paketnamen.
- `ps` zeigt veroeffentlichte Ports in Docker-Form (portsText in json.go).
- Die 22 Messabschnitte in docs/measurements.md sind die Belegsammlung des Projekts.
- Der Tracker liegt in .beads; das offene Ticket ist narwal-mcp (build gegen docker
  build vergleichen).

## Wonach du urteilst, in dieser Rangfolge

1. Sicherheit: was kann ein Angreifer aus einem boesartigen Image, einer
   OCI-Registry-Antwort oder einem compose.yaml erreichen? Pfad-Ausbruch aus dem
   Rootfs (Tar mit `../`, Symlinks, absolute Pfade), entpackte Rechte, Symlink im
   Cache, Race zwischen Extract und Mount, Rechte auf dem Store, Umgebungsvariablen
   im Box-Prozess, `-p`-Bindung, Netzwerk, was als root laeuft und was nicht.
2. Datenverlust und Aufraeumen: was bleibt liegen, was wird geloescht, was nimmt
   fremde Daten mit (stop, rm, --rm, abgebrochenes compose up, halb entpackte Layer).
3. Alltagstauglichkeit: was ein Agent oder Mensch als erstes tippt und was dann
   schiefgeht - falsche Fehlermeldung, Exit 0 trotz Fehler, stille Rueckfaelle,
   Pfade, die auf einem anderen Rechner nicht existieren, fehlendes `--help`.
4. Robustheit und Wartbarkeit: ungetestete Pfade mit Geld-Wirkung,
   Fehler, die verschluckt werden, toter Code, Doku, die dem Code widerspricht.

## Abgabe

Eine Datei `planner-recommendations.md` im Projektordner, auf Deutsch, hoechstens
250 Zeilen, so aufgebaut:

1. **Kurzfassung**: drei bis fuenf Saetze, was dieses Projekt im Alltag aushalten
   wuerde und was nicht.
2. **Befunde, nach Schwere sortiert**. Je Befund genau diese Felder:
   - `datei:zeile` - wo es steht (nur Stellen, die du wirklich gelesen hast)
   - Was passiert, in zwei Saetzen
   - Wie man es ausloest (Befehl oder Eingabe, falls ausprobierbar)
   - Fix als konkreter Vorschlag, mit der Pruefung, die ihn beweist
   - Stufe: "am Code belegbar" oder "nur auf dem Zielsystem zeigbar"
3. **Was ich nicht gelesen habe (und warum es zaehlen koennte)**.
4. **Was gut ist** - kurz, damit der Leser das Geruest erkennt.

Regeln fuer jede Aussage: jede Behauptung ueber Code mit `datei:zeile` aus einer
wirklich gelesenen Datei; ohne Fundstelle keine Aussage. Messwerte mit dem Befehl,
der sie erzeugt hat. Wenn du etwas nur vermutest, schreib "Vermutung" davor.
Keine Empfehlung ohne Pruefung - "Tests hinzufuegen" ist keine Empfehlung.

## Form

Erst eine Grobfassung von planner-recommendations.md anlegen (Kurzfassung plus
Befundliste nach Schwere), dann beim Lesen fortschreiben. Wenn dir die Zeit
ausgeht, ist die Grobfassung das Ergebnis.

Lies zuerst README.md, AGENTS.md, docs/ markdown, dann internal/narwal in der
Reihenfolge pull -> store -> extract -> run -> start -> exec -> net -> compose.
