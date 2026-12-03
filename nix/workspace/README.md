# Your Yeet services

Keep the files you deploy from this host in `~/yeet-services`. This workspace targets `localhost`. You can run `yeet status` from anywhere as the `yeet` user.

## Run a web server

```sh
cd ~/yeet-services
yeet run hello-web nginx:alpine --net=host -p 8080:80
curl http://localhost:8080
```

The port is published on the host. Choose a free port if 8080 is in use. After a successful deployment, Yeet adds the service to `yeet.toml`. Use `yeet logs hello-web` to read its logs or `yeet restart hello-web` to restart it.

## Run a Compose file

Keep each app’s Compose file and supporting files together. From the workspace directory:

```sh
mkdir -p hello-compose
cat > hello-compose/compose.yaml <<'YAML'
services:
  web:
    image: nginx:alpine
    ports:
      - "8081:80"
YAML
yeet run hello-compose ./hello-compose/compose.yaml --net=host
```

## Schedule a script

```sh
mkdir -p jobs
cat > jobs/clock.sh <<'SH'
#!/bin/sh
date -u
SH
chmod +x jobs/clock.sh
yeet run hello-clock ./jobs/clock.sh --cron='0 * * * *'
```

## Other payloads

For a Dockerfile, run `yeet run my-app ./my-app/Dockerfile`. For a long-running Linux executable built for this server, run `yeet run my-worker ./bin/my-worker`. On a host with KVM, `yeet run devbox vm://nixos/26.11` creates a microVM and `yeet ssh devbox` opens its shell.

Back up this directory alongside your other source files. Yeet keeps the running apps and their data in the storage chosen during installation. [Payload guide](https://yeetrun.com/docs/payloads)
