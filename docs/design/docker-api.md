# Die Docker Engine API für narwal: Erkennen statt Nachbauen

Stand 08.12.2026. Entscheidung von Martin: Ziel ist nicht Vollständigkeit,
sondern dass ein Agent bekommt, was er kennt und erwartet - docker. Was narwal
nicht kann, wird klar abgesagt, nicht stillschweigend ignoriert.

## Die Regel

Jede Anfrage endet in einer von drei Arten:

1. Sie läuft auf narwals eigenen Funktionen (dieselben wie `narwal run`, `logs`,
   `rm`, kein zweiter Weg durch die Hintertür).
2. Sie wird abgelehnt, im Docker-Fehlerformat `{"message": "..."}`, mit dem
   Grund: "narwal does not support HostConfig.Memory: no cgroups".
3. Sie wird nicht angeboten: der Endpunkt fehlt, und die Antwort nennt die
   Liste, die da ist (404 mit Klartext statt einer halb gefüllten Antwort).

Ein Feld, das wir ignorieren, ist ein Fehler - genau der Punkt, an dem ein
Agent später rätselt, warum sein Limit nicht wirkt.

## Transport

    narwal api [--listen unix:///run/narwal/docker.sock] [--label k=v]

- Vordergrundbefehl wie `narwal compose up`, kein Dienst, der von selbst läuft.
  Wer ihn braucht, startet ihn; wer ihn nicht braucht, hat keinen Socket.
- Voreinstellung: `$XDG_RUNTIME_DIR/narwal/docker.sock`, als root
  `/run/narwal/docker.sock`. Ein TCP-Port wird nicht angeboten.
- Der Socket hat 0600 bzw. die Gruppe der Aufrufers; ein Agent bekommt ihn über
  `DOCKER_HOST=unix://...`.

## Was schon läuft (08.12.2026)

Schritt 1 des Plans ist gebaut (`internal/narwal/api.go`) und mit der
offiziellen Go-SDK gemessen: `client.NewClientWithOpts(client.FromEnv,
client.WithAPIVersionNegotiation())` gegen `DOCKER_HOST=unix://...` beantwortet
`Ping` (API 1.43, OS linux), `ServerVersion`, `ImageList`, `ImagePull`
(Fortschritt als JSON-Zeilen, "Image is up to date" wenn nichts geholt wurde),
`ContainerList` (mit Labels), `ContainerLogs` (Rahmenformat, die SDK packt ihn
aus) und `ContainerInspect`. Alles andere antwortet 404 mit einer Nachricht, die
die angebotenen Pfade nennt.

Dazu, weil ein Agent ohne sie seine Boxen nicht wiederfindet: `run -l K=V`,
`labels:` im Compose-Service (plus `com.docker.compose.project` und
`com.docker.compose.service`) und `ps --filter label=K[=V]`.

Schritt 2 ist ebenfalls gebaut (`api_lifecycle.go`) und gemessen: `create`
(Spezifikation, Namen, Labels, Binds; Refusals für TTY, Limits, Devices,
Privileged, fremde NetworkModes und Restart-Policies; Tty, weil eine über die
API gestartete Box abgekoppelt läuft und ein Terminal ohne Leser hätte), `start` (304 wenn er
schon läuft), `wait` (Exit-Code), `kill` (Signal per Query), `stop` (SIGTERM,
dann SIGKILL nach `t`), `DELETE` (409 ohne force bei laufender Box) und
`/events` (create/start/die/destroy, dazu `health_status: <status>` beim Umschlag des Healthchecks; `?filters=` liest event, type und container und vergleicht beim event-Filter den Action-Namen, so dass `event=health_status` auch `health_status: healthy` trifft). Boxen in diesem Zustand führt `narwal ps`
als "Created", bis sie laufen.

Schritt 3 ist gebaut (`api_exec.go`): `exec` (create/start mit gehijackter
Verbindung, Exit-Code über `/exec/{id}/json`, stdin kommt an), `exec` mit
`"Tty": true` (der Befehl bekommt ein echtes Terminal in der Box; die Ausgabe
geht dann roh über die Verbindung statt in Rahmen, und `ConsoleSize` im
Start-Body setzt die Größe - ein Tty beim Start, das beim Create nicht bestellt
wurde, wird mit 400 abgelehnt, weil der Strom sonst mitten drin die Form
wechselt), `attach`
(Logstrom im Rahmenformat, stdin wird mit Grund abgelehnt) und `archive`
(tar hinein und heraus, mit dem Stat-Kopf, den die SDK liest; der Pfad kann die
Box nicht verlassen). Gemessen mit der Go-SDK und mit dem docker-CLI 27.3.1 aus
dem statischen Tarball: `docker run`, `run -d`, `ps`, `logs`, `exec`, `cp`,
`kill`, `wait`, `rm` laufen gegen den Socket, Exit-Codes kommen an (4 aus dem
Programm, 9 aus exec, 137 nach kill).

Zwei Messungen haben die Form bestimmt, nicht die Vermutung:

- `/wait` muss die Kopfzeilen **sofort** schreiben und den Body erst beim Ende:
  der docker-Client blockiert in `Do()`, bis er sie sieht. Vorher blieb ein
  `docker run` zwischen `create` und `start` stehen.
- `/attach` muss die Verbindung **vor** dem Warten auf den Start übernehmen:
  die CLI hängt sich an, bevor sie startet. Ein Handler, der erst auf den Start
  wartet und dann umschaltet, verklemmt beide.

Dazu eine Grenze, die aus narwal folgt: ein `NetworkMode`, den narwal nicht
bedient (`host`, `container:...`, ein Netzname), wird beim `create` mit Grund
abgelehnt - eine Box ohne Netz, während das Werkzeug eines erwartet, wäre die
stille Lüge, die diese API vermeidet.

Schritt 4, Netz und Ports (08.12.2026): `create` mit `NetworkMode: bridge`
setzt die Box auf das Netz aus `narwal net-init` (docker nennt es `bridge`),
`HostConfig.PortBindings` wird zu narwals `HOST:BOX`-Liste, und `start` holt die
Adresse vor dem Start (reconcile, dann `allocateOn` unter dem Netz-Lock) - sonst
verweigert die Init den Start ohne Adresse. `docker network ls` und
`network inspect` beantworten die vorhandenen Netze, `network create` wird mit
Grund abgelehnt (ein Netz ist eine Bridge mit Subnetz und braucht root).

Gemessen mit dem docker-CLI (root, eigenes Netz 10.44.0.0/16):
`docker run -d --name web -p 8080:80 alpine ...` -> `curl 127.0.0.1:8080`
liefert die Seite der Box, `docker port web` -> `80/tcp -> 0.0.0.0:8080`,
`docker inspect` -> `bridge ip=10.44.0.2`, `docker ps` -> `Up 2s|80/tcp`, und
eine zweite Box mit `--network bridge` erreicht 10.44.0.2 direkt. Nach `rm` ist
die Adresse wieder frei (`boxes: {}`).

Eine Regel fiel dabei auf: die docker-CLI schickt für `docker run -p 8080:80`
`NetworkMode: "default"` UND PortBindings. "default" allein heißt bei narwal
kein Netz; sobald ein Port genannt ist, ist das eine Anfrage nach einem Netz,
und die Box landet auf der Bridge. `none` plus Ports wird mit Grund abgelehnt.

Schritt 5, der Beweis am Werkzeug (08.12.2026): testcontainers-go v0.34.0 und v0.45.0
startet einen Container, wartet auf den Port, fuehrt einen Befehl aus, kopiert
eine Datei hinein und heraus, liest die Logs und beendet ihn - alle acht
Schritte gruen, mit `TESTCONTAINERS_RYUK_DISABLED=true`. Es hat vier Luecken
gefunden, die keine SDK-Probe zeigte: einen zufaelligen Host-Port (jetzt `0:BOX`,
vom Start vergeben und in `spec.json` festgehalten), `ImageInspect.Size` als
Text statt Bytes, gzip im `PUT /archive`, und einen `filters`-Parameter, der als
`map[string][]string` gelesen wurde - die CLI schickt diese Form, eine SDK die
Form `{"label":{"k=v":true}}`, also kam vorher jeder Filter leer zurueck und die
Liste enthielt jede Box. Ryuk laeuft inzwischen: der Reaper startet, erreicht den
Socket und beendet seine Boxen (08.12.2026, v0.34.0 und v0.45.0, acht von acht
Schritten gruen ohne TESTCONTAINERS_RYUK_DISABLED). Drei Fehler lagen in narwal,
nicht in Ryuk: das Mount-Ziel folgte absoluten Symlinks auf den Host, der
71-Zeichen-Name brach sethostname, und "started" hiess noch nicht "der Port
antwortet".

Zwei Grenzen, die bleiben: Logs sind reine stdout-Rahmen, weil eine Box beide
Ströme in eine Datei schreibt; und der Socket hat 0600, weil es keine
Authentifizierung gibt. Dazu eine, die aus narwal folgt: wird eine Box während
des Aufbaus ihres Roots gestoppt (wenige Millisekunden nach dem Start), meldet
"wait" 137 statt 143, weil die Init den Code nicht mehr schreiben konnte - das
ist ehrlicher als eine Zahl zu erfinden.

## Was ein Agent wirklich aufruft

Aus den SDKs bekannt, in dieser Reihenfolge des Nutzens:

| Anfrage | narwal dahinter |
|---|---|
| `GET /_ping`, `GET /version` | Konstante: API 1.43, "OK" - SDKs prüfen beides zuerst |
| `GET /info` | dieselben Zahlen wie `narwal version --format json` |
| `POST /images/create?fromImage=REF` | `pull` mit Fortschrittsstrom |
| `GET /images/json` | Store-Inhalt |
| `POST /containers/create` | `runSpec` bauen (Name, Image, Cmd, Env, Binds, User, Labels) |
| `POST /containers/{id}/start` | `startBox`, immer im Hintergrund (die API ist asynchron) |
| `POST /containers/{id}/wait` | Exit-Datei der Box abwarten |
| `GET /containers/{id}/logs` | Log-Datei, im Docker-Rahmenformat |
| `GET /containers/json`, `GET /containers/{id}/json` | `ps` / `inspect` |
| `POST /containers/{id}/kill`, `/stop`, `DELETE /containers/{id}` | Signal, `stop`, `rm` |
| `GET /events` | create/start/die/destroy/health_status aus dem Box-Verzeichnis, `?filters=` fuer event, type und container |

Schritt 2, weil Werkzeuge wie Testcontainers es brauchen:

| `POST /containers/{id}/exec` + `/exec/{id}/start` | `exec` mit gehijackter Verbindung |
| `GET/PUT /containers/{id}/archive` | Datei in die Box legen/holen |
| `POST /containers/{id}/attach` | stdin/stdout an die Box |

Was wir ausdrücklich nicht anbieten: `build`, `swarm`, `/volumes`, `/plugins`,
`/secrets`, `/configs`, Netzwerk-Endpunkte ausser `ls`, Restart-Policies jenseits
von `no`/`always`, Healthchecks, `--privileged`, `HostConfig.Memory`, `NanoCpus`,
`Devices`, `CgroupParent`. Jedes davon bekommt im `create` einen 400 mit Grund.

## Was narwal dafür bekommt

Klein und zur Sache:

- `runSpec.Labels` (map) plus `-l/--label` in `run` und `compose`; die API
  filtert `/containers/json?filters={"label":...}` darauf. Ohne Labels kann
  ein Agent seine Boxen nicht wiederfinden und nicht aufräumen - das ist der
  wichtigste Einzelschritt.
- `narwal api` als Befehl, ein Datei-Lock gegen zwei Instanzen.
- Der Stream-Rahmen (8 Byte Kopf, dann Nutzlast) für Logs, attach und exec.

## In welcher Reihenfolge

1. Gerüst und Lesen (etwa 500 Zeilen): Socket, `_ping`, `version`, `info`,
   `/images/json`, `/images/create`, `/containers/json`, `/{id}/json`,
   `/containers/{id}/logs`. Prüfkriterium: ein Go-Programm mit dem offiziellen
   Docker-SDK listet Images, zieht eines, liest den Log einer per CLI
   gestarteten Box.
2. Leben (etwa 500 Zeilen): `create`, `start`, `wait`, `kill`, `stop`, `rm`,
   `events`, Labels. Prüfkriterium: `docker run --rm alpine echo hi` mit
   `DOCKER_HOST` auf den Socket, `docker ps`, `docker logs`, `docker rm`.
3. Werkzeuge (etwa 400 Zeilen): `exec` mit gehijacktem Strom, `archive`,
   `attach`. Prüfkriterium: ein Testcontainers-artiger Ablauf - Box starten,
   exec, Datei hineinlegen, Exit-Code lesen.

Jeder Schritt endet mit einer Messung in docs/measurements.md (welches SDK,
welche Fassung, welche Anfrage, welche Antwort).

## Wie wir es beweisen

- Nicht mit curl allein: der Beweis ist ein Programm, das die offizielle
  Docker-SDK benutzt, weil genau das ein Agent tut.
- Zweitens das docker-CLI als statisches Binary (wie kern es mitliefert) mit
  `DOCKER_HOST=unix://...`.
- Der eigene Weg bleibt der bessere: die API ist ein Adapter, kein zweiter
  Motor. Wer narwal ohne API benutzt, merkt keinen Unterschied.

## Offene Entscheidungen

- Socket-Pfad und ob `narwal api` auch als root laufen darf (heute: ja, dann
  liegen Boxen wie bei `narwal run` als root).
- Ob `/containers/create` ein unbekanntes Feld ablehnt, aber bekannte
  Teilmengen akzeptiert (`HostConfig.Binds` ja, `HostConfig.DNS` nein).
- Unter akmesh gilt Landlock: der Socket muss in einem erlaubten Verzeichnis
  liegen, sonst scheitert `bind`. Das ist eine Vorgabe an akmesh, nicht an den
  Agenten.
