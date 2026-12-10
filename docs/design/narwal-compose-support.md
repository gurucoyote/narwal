# narwal compose: was geht, was nicht

Stand: 05.12.2026. Diese Datei sagt ehrlich, wo narwal compose bei docker
aufhört. Drei Antworten gibt es: es geht, es wird mit einer klaren Meldung
abgelehnt, oder es wird ignoriert - und ignoriert wird nur, was nichts
verändert.

## Es geht

- config: die Datei streng lesen, unbekannte Schlüssel mit Zeile ablehnen,
  den gelesenen Plan ausgeben.
- up -d / down / ps / logs / exec.
- image, build (context, dockerfile), command und entrypoint in Kurz- und
  Listenform, environment als Abbildung und als Liste, working_dir, hostname,
  user (als Name, der in der Box aufgelöst wird), container_name.
- ports in der Form HOST:BOX und nur tcp. Ein udp-Port wird abgelehnt.
- volumes als source:target, nur Bind-Mounts vom Host.
- networks: ein Netz je Dienst, mit DROP-Regeln zwischen den Netzen wie bei
  docker. Der Dienstname löst im Netz auf.
- depends_on als Liste und mit Bedingung (service_started, service_healthy).
- healthcheck mit test, interval, timeout, retries, start_period; die Definition
  geht in den runSpec der Box, deren Init sie periodisch ausfuehrt, und up,
  depends_on service_healthy und ps lesen den Status aus der health.json der Box
  (docs/design/healthcheck.md).
- restart mit no, always, unless-stopped, on-failure, angewendet beim Anlauf
  und beim nächsten up. Kein Dauer-Watcher.
- profiles mit --profile NAME: Dienste mit Profil starten nur, wenn das
  Profil gewählt wurde.
- up --force-recreate (auch --force-reload), --remove-orphans, --no-build.
- down --rmi local entfernt die selbst gebauten Bilder.
- ps --format=json mit Name, Service, Image, ID, State, Health, ExitCode,
  CreatedAt, RunningFor, Ports, Networks, Labels.

## Es wird abgelehnt, mit Hinweis auf docker

- deploy: Cluster-Platzierung (Swarm). narwal führt keinen Cluster.
  Die Meldung sagt ausdrücklich "use docker instead".
- include: das Einbinden weiterer Dateien. Keine Merge-Regeln, kein
  Schweigen.
- depends_on mit service_completed_successfully: dazu müsste jemand einem
  Dienst beim Beenden zusehen, und narwal schaut nichts dauernd zu.

## Es wird nicht erzwungen (und steht deshalb nicht in der Datei)

- Speicher- und CPU-Grenzen (mem_limit, cpus, mem_reservation, cpuset,
  pids_limit): narwal vergibt keine cgroups. Eine Grenze, die nicht greift,
  wäre schlimmer als gar keine, denn dann glaubt die Datei etwas, das nicht
  stimmt.
- Geräte (devices), GPU, privileged, cap_add, shm_size, ulimits, sysctls,
  tmpfs, dns, dns_search, extra_hosts, networks als mehr als ein Netz je
  Dienst, network_mode, ipc, pid: alles Dinge, die in einem Namensraum ohne
  Daemon keinen festen Ort haben.
- Benannte Volumes: volumes am Projekt sind kein Store bei uns. Bind-Mounts
  genügen, weil narwal ohnehin lokal läuft.
- build.args, build.cache_from, build.pull: der Build ist unser eigener und
  hat seine Grenzen; was er nicht kann, steht in docs/measurements.md.

## tty und stdin_open

`tty: true` gibt dem Programm des Dienstes ein Terminal, wie dockers tty. Der
Dienst läuft abgekoppelt, also schreibt das Programm ins Log, ob jemand
anhängt oder nicht, und ein Leser kann jederzeit dazukommen: `narwal attach`.
Ein Terminal bringt den stdin mit (Tippen muss irgendwo ankommen), also braucht
es kein `stdin_open` daneben. Gemessen 10.12.2026: Dienst mit `tty: true`,
attach zeigt den Prompt, `stty size` 28x92, nach Resize 44x133, Ablösen mit
Strg-P Strg-Q (Exit 1, Dienst läuft weiter), die Sitzung steht im Log.

`stdin_open: true` ist dockers OpenStdin und heißt bei narwal dasselbe wie
`-d -i`: der Dienst bekommt eine offene Pipe auf stdin, und `narwal attach`
tippt hinein (die Ausgabe liest attach aus dem Log). Ohne den Schalter läuft
eine abgekoppelte Box mit /dev/null auf stdin, wie bei docker. Gemessen
10.12.2026: Dienst mit `stdin_open: true`, attach schickt eine Zeile, die Box
antwortet `got:zeile`, und die Zeile steht im Log.

## Regel

Was nicht geht und stattdessen still wäre, wird abgelehnt. Was keine Wirkung
hat, steht hier. Was wirkt, wird gemessen.
