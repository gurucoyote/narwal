# Dogfood: narwal compose mit drei abhängigen Diensten

Stand 06.12.2026. Gelaufen mit `/root/akmesh/akmesh` (24.023.267 Bytes, gebaut
06.12. 13:33) auf Alpine in WSL2, als root. Der Pfad nennt den Rechner, auf
dem der Lauf stattfand. Alle Schritte benutzen nur
akmesh-Befehle: `sh`, `jq`, `narwal`, `cat`, `ls`, `touch`, `ps`.

Ziel: Drei Dienste, die voneinander abhängen (db -> cache -> api), mit zwei
eingebauten Fehlern. Der Lauf muss beide Fehler über narwal-Werkzeuge und jq
finden, nicht durch Raten in der Datei.

## Voraussetzungen

- root auf dem Host: `boxnet` braucht Bridge und veth; das Standardnetz
  `narwal0` existiert bereits (`narwal network ls`).
- Das Image `alpine` liegt im Store (`narwal images`).
- `nsenter` auf dem Host: `narwal exec` übergibt den Namespace-Wechsel an
  util-linux, weil Go das nicht kann (siehe docs/design/narwal-docker-compat.md).
- Eine reine akmesh-Umgebung, damit kein Host-Werkzeug dazwischenkommt:

```
mkdir -p bin
for n in sh jq ls cat touch mkdir sleep echo ps rm tail grep wc sort head \
         tee date id which env sed tr cut uniq xargs cp mv awk mktemp \
         printf test true false narwal akmesh; do
  akmesh ln -sf /root/akmesh/akmesh bin/$n
done
export PATH=$PWD/bin:/usr/bin:/bin
```

`/usr/bin:/bin` bleibt nur wegen `nsenter` im PATH. Alles, was akmesh auch
kann (ls, cat, jq, sh), kommt aus akmesh, weil bin/ zuerst steht.

## Der Ausgangszustand (compose.yaml)

```
name: dogfood

services:
  db:
    image: alpine
    command: ["/bin/sh", "-c", "echo ready > /data/ready; exec sleep 100000"]
    volumes:
      - ./data:/data
    healthcheck:
      test: ["CMD-SHELL", "test -f /data/ready"]
      interval: 1s
      timeout: 2s
      retries: 5
    restart: no

  cache:
    image: alpine
    depends_on:
      db:
        condition: service_healthy
    command: ["/bin/sh", "-c", "touch /tmp/cache.ready; exec sleep 100000"]
    healthcheck:
      test: ["CMD-SHELL", "test -f /run/cache.ready"]
      interval: 1s
      timeout: 2s
      retries: 5
    restart: no

  api:
    image: alpine
    depends_on:
      cache:
        condition: service_healthy
    command: ["/bin/sh", "-c", "touch /app/up; exec sleep 100000"]
    healthcheck:
      test: ["CMD-SHELL", "test -f /app/up"]
      interval: 1s
      timeout: 2s
      retries: 5
    restart: no
```

Fehler 1: cache schreibt seine Marke nach `/tmp`, der Healthcheck sucht sie in
`/run`. Fehler 2: api schreibt nach `/app`, das es im Alpine-Image nicht gibt;
`touch` scheitert, das Shell-Kommando läuft mit `exec sleep` weiter, die Box
läuft also, ist aber nie gesund.

## Ablauf

### 1. Plan lesen

```
akmesh narwal compose config
```

Gibt die Datei normalisiert zurück (`depends_on: cache: service_healthy` usw.).
Prüft nur die Form, nicht die Pfade in den Kommandos.

### 2. Starten

```
akmesh narwal compose up -d
```

Echte Ausgabe:

```
Started db (db)
db starting
Started cache (cache)
cache starting
narwal compose: service "cache": health check did not pass within 2s (2 attempts)
exit=1
```

db und cache laufen, api wurde nie gestartet. Das ist die Abhängigkeitskette:
api wartet auf `service_healthy` von cache, cache wird nie gesund.

### 3. Wer läuft wirklich? (narwal ps + jq)

`compose ps` hilft hier nicht, weil der abgebrochene up keinen State
geschrieben hat (siehe Befund 1). Deshalb auf Box-Ebene:

```
akmesh narwal ps --format json > psb.json
akmesh jq -sr '.[] | [.Names,.State] | @tsv' psb.json
```

```
cache	running
db	running
```

`jq -s` ist Pflicht: `narwal ps --format json` schreibt ein Objekt je Zeile wie
docker, also kein JSON-Array.

### 4. Warum ist cache nicht gesund?

```
akmesh narwal logs cache
akmesh narwal exec cache /bin/sh -c 'ls -l /run /tmp'
```

Log ist leer (das Kommando schreibt nichts). Der Blick in die Box zeigt die
Ursache:

```
/run:
total 4
drwxr-xr-x    2 root     root          4096 Dec  4 16:59 lock

/tmp:
total 0
-rw-r--r--    1 root     root             0 Dec  6 13:27 cache.ready
```

Die Marke liegt in `/tmp`, der Healthcheck sucht in `/run`.

### 5. Fix 1 und neu starten

In der Datei `touch /run/cache.ready` statt `/tmp/cache.ready`. Neu starten
muss `--force-recreate`, weil die alten Boxen noch laufen und ohne State nicht
über `down` erreichbar sind:

```
akmesh narwal compose up -d --force-recreate
```

```
Started db (db)
db starting
Started cache (cache)
cache healthy
Started api (api)
api starting
exit=0
```

Jetzt läuft die Kette durch, aber api ist nicht gesund. up meldet trotzdem 0 -
wie docker, das einen ungesunden Dienst ebenfalls nicht als Fehler zählt.

### 6. Das Gate: sind alle gesund?

```
akmesh narwal compose ps --format=json > ps.json
akmesh jq -s -e 'all(.[]; .State=="running" and .Health=="healthy")' ps.json
```

Exit 1 = mindestens ein Dienst nicht gesund. Welcher:

```
akmesh jq -cs '.[] | select(.Health != "healthy") | {Service,State,Health,ExitCode}' ps.json
```

```
{"ExitCode":0,"Health":"unhealthy","Service":"api","State":"running"}
```

`ExitCode` 0 und `State` running: die Box lebt, nur der Healthcheck schlägt
fehl. Genau diese Kombination trennt "Prozess tot" von "Prozess da, Dienst
kaputt".

### 7. api untersuchen

```
akmesh narwal inspect api | akmesh jq -c '.State, .Config.Cmd'
akmesh narwal exec api /bin/sh -c 'ls -ld /app; echo code=$?'
akmesh narwal logs api
```

```
{"Dead":false,"ExitCode":0,...,"Pid":110298,"Running":true,"Status":"running"}
["/bin/sh","-c","touch /app/up; exec sleep 100000"]
ls: /app: No such file or directory
code=1
touch: /app/up: No such file or directory
```

`inspect` sagt "läuft", das Log nennt den Grund, `exec` bestätigt ihn am
Dateisystem der Box.

### 8. Fix 2 und Abschluss

Kommando und Healthcheck auf `/tmp/api.up` umstellen, dann:

```
akmesh narwal compose up -d --force-recreate
akmesh narwal compose ps --format=json > ps3.json
akmesh jq -s -e 'all(.[]; .State=="running" and .Health=="healthy")' ps3.json
akmesh jq -sr '.[] | [.Service,.State,.Health,.ExitCode] | @tsv' ps3.json
```

```
api	running	healthy	0
cache	running	healthy	0
db	running	healthy	0
gate exit=0
```

### 9. Aufräumen

```
akmesh narwal compose down
akmesh narwal ps --all --format json
```

```
Removed db
Removed cache
Removed api
```

Danach keine Box mehr, `/root/.cache/narwal/compose/dogfood.json` ist weg.

## Die jq-Bausteine und was sie leisten

- `-s` fasst die Zeilen zu einem Array zusammen. Ohne `-s` läuft der Filter je
  Objekt, und `.[]` scheitert.
- `-s -e 'all(.[]; ...)'` als Gate: Exit 0 heißt "alles in Ordnung", Exit 1
  "mindestens einer nicht". Damit lässt sich der Zustand in einem Skript
  prüfen, ohne den Text zu lesen.
- `select(.Health != "healthy")` statt `grep unhealthy`, weil Health leer sein
  kann (Dienst ohne Healthcheck) und ein Textfilter das als Fehler zählt.
- `[.Service,.State,.Health,.ExitCode] | @tsv` ist die Zeile, die ein Mensch
  oder Screenreader am besten liest: eine Aussage pro Zeile, keine Klammern.
- `{Service,State,Health,ExitCode}` baut das Objekt in fester Schlüsselreihen-
  folge, damit die Ausgabe stabil bleibt.

## Was der Lauf gefunden hat

1. **Abbruch ohne State (Fehler, behoben am 06.12.2026, acmesh-p0wj).** Bricht `up` beim Warten auf einen gesunden
   Vorgänger ab (`internal/narwal/compose_up.go`, der `return 1` nach
   `waitHealthy`), wurde der State nicht geschrieben. Folge, gemessen: `compose
   ps --format=json` meldete alle drei Dienste als `created` mit leerer `ID`,
   `compose down` antwortete "this project is not up", während db und cache
   liefen. Nur `narwal ps` fand die Boxen noch. Das widersprach der Absicht im
   Code ("an aborted up still leaves down something to remove").
   Fix: `savePartial` schreibt an jeder Abbruchstelle den Teilzustand, gemischt
   mit einem älteren State, und misst die Health der gestarteten Dienste vorher
   frisch. Nachgemessen nach dem Fix, gleiche Datei, gleicher Ablauf:
   `db running healthy`, `cache running unhealthy`, `api created`; `compose
   down` entfernt db und cache, danach null Boxen.
2. **up mit Exit 0 trotz ungesundem Dienst.** Verhält sich wie docker, ist aber
   eine Falle für Skripte: der Zustand steht nur in `Health`, nicht im Exit-Code.
   Deshalb das jq-Gate.
3. **exec brauchte nsenter vom Host (behoben am 06.12.2026, acmesh-yiqv).** In
   einer Umgebung, deren PATH nur akmesh-Namen enthält, scheiterte jeder
   Healthcheck und jedes `exec` mit "narwal exec: no such file or directory".
   Fix: der Rückfallweg joint mnt, uts, ipc und pid selbst (unshare(CLONE_FS)
   zuerst, LockOSThread, Kommando als Kind) und sucht den Befehl über den PATH
   der Box. Nachgemessen: der ganze Lauf oben, mit PATH nur aus
   akmesh-Symlinks, drei Dienste healthy, Gate 0.
4. **Die erste Health-Abfrage war eine Race (behoben am 06.12.2026,
   acmesh-m56s).** Nach dem Start fragte `up` den Healthcheck genau einmal ab,
   während die Box ihr eigenes Kommando noch nicht ausgeführt hatte. Gemessen:
   `api starting`, und unmittelbar danach war `/tmp/api.up` in der Box da.
   Drei Läufe derselben Datei gaben unterschiedliche Antworten, ein jq-Gate
   direkt nach `up` fiel dadurch gelegentlich durch. Fix: `runHealthTest`
   wiederholt die Probe bis zu viermal mit 200 ms Pause. Nachgemessen: drei
   Läufe hintereinander `healthy=3 starting=0`, Gate jeweils 0.
5. **compose ps zeigte einen alten Stand (behoben am 06.12.2026,
   acmesh-o3rf).** Health kam aus der State-Datei und war damit ein Stand vom
   Start. Ein Dienst, der danach kippte, blieb "healthy". Gemessen: Marke in
   der Box gelöscht (`narwal exec api rm -f /tmp/api.up`), State sagte weiter
   `"api":"healthy"`, ps jetzt `unhealthy`; Marke zurück, ps wieder `healthy`.
   Dauer: 31 ms bei gesunden Diensten, 658 ms wenn einer die vier Proben
   braucht.

## Nach dem Fix: der Beweis in drei Läufen

```
for i in 1 2 3; do
  narwal compose up -d --force-recreate > r$i.log 2>&1
  grep -c healthy r$i.log; grep -c starting r$i.log
done
narwal compose ps --format=json | jq -s -e 'all(.[]; .State=="running" and .Health=="healthy")'
```

```
run 1: exit=0 healthy=3 starting=0
run 2: exit=0 healthy=3 starting=0
run 3: exit=0 healthy=3 starting=0
gate exit=0
```

Danach `narwal compose down` entfernt alle drei Boxen, `narwal ps --all
--format json` zählt 0.


## Grenzen, die der Lauf gezeigt hat

- `timeout` im Healthcheck begrenzt das gesamte Warten, nicht den einzelnen
  Versuch: mit `timeout: 2s` und `interval: 1s` kam "did not pass within 2s
  (2 attempts)".
- `compose ps` misst `Health` jetzt live über den Healthcheck der laufenden
  Box (seit acmesh-o3rf); die State-Datei behält den letzten Stand von `up`,
  ist aber nicht mehr die Anzeige. Kosten: 31 ms bei gesunden Diensten,
  658 ms wenn einer die vier Proben bis zum Nein braucht.
- Kein Dauer-Watcher: `restart` wirkt beim Anlauf und beim nächsten up, nicht
  dazwischen.
