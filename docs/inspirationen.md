# Woher die Idee kommt: kiri und kern

Stand 08.12.2026. Zahlen über die GitHub-API geholt (`gh api repos/...`), Texte
aus den Release-Notizen der beiden Projekte.

## Was narwal übernommen hat - Ideen, kein Code

Der Entwurf, den beide vorleben: kein Daemon, ein statisches Binary, OCI-Images
und `docker-compose.yml` lesen, statt eine eigene Sprache zu erfinden. In narwal
steckt keine Zeile von ihnen; was verlinkt ist, steht in NOTICE, und das ist die
Go-Standardbibliothek, `golang.org/x/sys`, netlink und yaml.

## kiri - libracoder/kiri (Rust, Apache-2.0)

Gelesen am 15.11.2026 (`docs/kiri.md`), damals 0.2.1. Heute: v0.3.2 vom
07.12.2026, rund 16.700 Sterne.

- 0.3.0 (30.11.): eine eigene Build-Engine, "Kiri Forge", läuft jetzt bei
  `kiri build` als Standard (laut Notizen bis 23x schneller als BuildKit, ab
  leerer Maschine 1,8x); neue Befehle `doctor`, `engine`, `scan`, `registry`;
  Compose und USB raus aus Beta; mehrere Sicherheitslücken geschlossen.
- 0.3.1 (07.12.): Speicher-Umbau, jede Schicht liegt nur noch einmal auf der
  Platte, Caches mit Obergrenze und automatisches Aufräumen; Kiri Share mit
  Passwort; auf Linux SELinux-Confinement (`container_t` mit MCS-Kategorien);
  `docker ps` lernt die fehlenden Filter.
- 0.3.2 (07.12.): Hotfixes; die Update-Signaturprüfung hatte auf Windows jedes
  Update verweigert, weil die Windows-Pakete noch nicht signiert sind.

Einordnung: kiri geht weg von der schlanken Runtime hin zum Schreibtisch-Produkt
(GUI, Cloud-Share, Signatur, eigener Builder). Auf Linux bleibt es rootgebunden,
rootless gibt es dort weiterhin nicht. Für narwal ist daran keine neue
Engine-Lehre, aber eine Bestätigung: klein ist der Kern, die Werkzeuge sind die
echten Docker-Programme.

## kern - getkern/kern (Rust, Apache-2.0)

Am 22.11.2026 selbst gebaut und gestartet (`docs/container-runtime-go.md`),
damals um 0.56.0 mit 498 Sternen. Heute: v0.62.0 vom 02.12.2026, letzter Push
05.12.2026, 500 Sterne.

- 0.56.0: `kern exec` läuft als der Nutzer der Box (`USER` oder `--user`), Root
  nur mit `-u root`; alle Release-Dateien signiert; Compose-Details.
- 0.61.0: macOS vollständig (kleine Linux-VM), Sandboxen aus der Shell
  (`kern sandbox run 'print(6 * 7)'`), als root laufen Images, die Eigentümer
  ändern (nginx, postgres, redis), ohne Einrichtung; Docker-API-Kompatibilität
  (`kern compat docker enable`); fünf geänderte Voreinstellungen, unter anderem
  Netz standardmäßig an, seccomp antwortet mit EPERM statt zu töten.
- 0.62.0: `kern port-forward`, `kern exec --isolate` (eigene Prozesse, Netz und
  `/tmp` in der Box), `--security-opt seccomp-deny-extra`, Volumes mit
  Unterpfad, mehr Signalnamen; und WSL ohne systemd wartet nicht mehr 2 s:
  `kern run --rm alpine true` von rund 2040 ms auf 5 bis 7 ms.

Einordnung: kern beantwortet unabhängig genau die Fragen, an denen narwal
zuletzt gearbeitet hat - exec als Nutzer der Box (unser keep-id), Startzeit auf
WSL2 - und hat dabei dieselbe Linie: ein Binary, kein Daemon, compose-Datei
unverändert. Wer bei uns an seccomp, Signatur oder Startzeit arbeitet, liest
dort zuerst.

## Was das für narwal heißt

- Die Linie ist bestätigt: kein Daemon, ein statisches Binary, fremde Formate
  lesen statt eigene zu erfinden.
- Bei drei Punkten gab es dort schon eine Antwort; zwei sind seit 08.12.2026 bei
  uns umgesetzt: signierte Prüfsummen (Vorbild kern 0.56) und eine seccomp-
  Denylist (Vorbild kern 0.62, bei uns kürzer und ohne Allowlist-Umbau). Offen
  bleibt die Allowlist mit AUDIT-Modus und der Blick auf Startzeit und
  Capabilities.
- narwal bleibt bei Go und bei einer id ohne Sub-IDs; beides steht im README als
  Unterschied, nicht als Lücke.
