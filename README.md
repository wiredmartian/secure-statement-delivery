# Secure Statement Delivery API

A Go (Gin) service that lets bank customers request PDF statements for an account and date range, then download them through short-lived, audited links.

- **Auth:** email and password (Argon2id), JWT access tokens, rotating refresh tokens with reuse detection, login lockout.
- **Statements:** requested for any range up to 3 years. PDFs are generated in the background by an in-process worker pool and stored in a private S3 bucket. Repeat requests for the same range reuse the existing PDF unless new transactions have arrived.
- **Downloads:** presigned S3 URLs, valid for 5 minutes by default (15 at most). Every link issued is recorded in an audit table.
- **Storage:** PostgreSQL. Migrations are embedded in the binary and applied on startup.

The full endpoint specification is in [`docs/`](docs/).

## Contents

1. [Prerequisites](#1-prerequisites)
2. [Set up AWS (S3 bucket and credentials)](#2-set-up-aws-s3-bucket-and-credentials)
3. [Configure](#3-configure)
4. [Run with Docker (recommended)](#4-run-with-docker-recommended)
5. [Run without Docker](#5-run-without-docker)
6. [Try it: log in, request and download a statement](#6-try-it-log-in-request-and-download-a-statement)
7. [Run the tests](#7-run-the-tests)
8. [Configuration reference](#8-configuration-reference)
9. [Deploying to AWS Fargate](#9-deploying-to-aws-fargate)
10. [Troubleshooting](#10-troubleshooting)
11. [Project layout](#11-project-layout)

## 1. Prerequisites

| Tool | Needed for | Check |
|---|---|---|
| Docker with Compose v2 | Section 4 | `docker compose version` |
| Go 1.27.1+ | Sections 5 and 7 | `go version` |
| An AWS account and the AWS CLI | The S3 bucket | `aws --version` |
| [Insomnia](https://insomnia.rest/download) | Section 6 | |
| `openssl` | Section 3 (generating a key) | |

PDFs are stored in a **real S3 bucket in your own AWS account**. There is no local S3 emulator. Everything else (PostgreSQL, the API) runs locally.

## 2. Set up AWS (S3 bucket and credentials)

You only need to do this once.

### 2.1 Create a private bucket

Bucket names are global, so pick your own. Use a region close to you.

```sh
export AWS_REGION=eu-west-1
export S3_BUCKET=statements-<something-unique>

aws s3api create-bucket --bucket "$S3_BUCKET" --region "$AWS_REGION" \
  --create-bucket-configuration LocationConstraint="$AWS_REGION"

aws s3api put-public-access-block --bucket "$S3_BUCKET" \
  --public-access-block-configuration \
  BlockPublicAcls=true,IgnorePublicAcls=true,BlockPublicPolicy=true,RestrictPublicBuckets=true
```

In `us-east-1`, leave out the `--create-bucket-configuration` line.

Optional, but recommended: add a lifecycle rule so S3 also deletes old PDFs. This is a backstop: the API already deletes each PDF 15 minutes after its statement expires, which is 30 days after generation (`STATEMENT_RETENTION`).

```sh
aws s3api put-bucket-lifecycle-configuration --bucket "$S3_BUCKET" --lifecycle-configuration '{
  "Rules": [{"ID": "expire-statements", "Status": "Enabled",
             "Filter": {"Prefix": "statements/"}, "Expiration": {"Days": 31}}]
}'
```

### 2.2 Credentials and permissions

The API uses the standard AWS credential chain. Locally, use either:

- **a named profile** in `~/.aws`, set with `AWS_PROFILE`. If the profile uses SSO, run `aws sso login --profile <name>` first.
- **access keys**, set with `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` and, for temporary credentials, `AWS_SESSION_TOKEN`.

Whichever you use needs at least this policy. Replace `YOUR_BUCKET`.

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": ["s3:PutObject", "s3:GetObject", "s3:DeleteObject"],
      "Resource": "arn:aws:s3:::YOUR_BUCKET/statements/*"
    },
    {
      "Effect": "Allow",
      "Action": "s3:ListBucket",
      "Resource": "arn:aws:s3:::YOUR_BUCKET"
    }
  ]
}
```

`s3:ListBucket` is used by the readiness check (`HeadBucket`). The S3 objects are encrypted with SSE-S3 (AES-256).

Check that the credentials work:

```sh
aws s3 ls "s3://$S3_BUCKET" --profile <name>    # no error means access works
```

## 3. Configure

```sh
git clone <this repository>
cd secure-statement-delivery
cp .env.example .env
```

Edit `.env` and set at least these:

| Variable | Value |
|---|---|
| `S3_BUCKET` | Your bucket from step 2.1 |
| `AWS_REGION` | The bucket's region |
| `AWS_PROFILE` | Your profile name, or leave it empty and add the `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` lines |
| `JWT_SIGNING_KEY` | Output of `openssl rand -base64 48` |

`.env` is git-ignored. Both Docker Compose and `go run` read it.

If port 5432 is already in use on your machine (for example by a local PostgreSQL), set `POSTGRES_PORT=55432`. For section 5, also change the port in `DATABASE_URL` to match.

## 4. Run with Docker (recommended)

### 4.1 Start everything

```sh
docker compose up --build
```

or, the same thing:

```sh
make stack
```

This builds the image and starts three containers in order:

1. **postgres**: PostgreSQL 17, with data kept in a named volume.
2. **seed**: applies the database migrations, creates a demo user with three accounts and about three years of transactions (roughly 108,000 in total, 25,000 to 50,000 per account), prints the login details, then exits. If the demo user already exists, it does nothing.
3. **api**: the service on <http://localhost:8080>. It starts once seeding has finished.

The first build takes a minute or two. Look for this in the output:

```
seed-1  | Demo user
seed-1  |   email     demo@example.com
seed-1  |   password  correct-horse-statement-42
...
seed-1  | Try it
seed-1  |   Import docs/insomnia/secure-statement-delivery.json into Insomnia, then send:
...
api-1   | {"level":"INFO","msg":"listening","addr":":8080"}
```

### 4.2 Check it is up

In a second terminal:

```sh
curl -s localhost:8080/health          # {"status":"ok"}: the process is running
curl -s localhost:8080/health/ready    # checks the database and the S3 bucket
docker compose ps                      # api should show (healthy)
```

If `/health/ready` reports S3 as failing, the credentials or bucket are wrong. See [Troubleshooting](#10-troubleshooting).

Now go to [section 6](#6-try-it-log-in-request-and-download-a-statement).

### 4.3 Useful commands

```sh
docker compose logs -f api                         # follow API logs (JSON)
docker compose run --rm seed -reset                # wipe the demo user's data and seed again
docker compose down                                # stop, keeping the database
docker compose down -v                             # stop and delete the database volume
docker compose up -d postgres                      # only PostgreSQL (for section 5)
```

### 4.4 The image on its own

The `Dockerfile` builds a single image with two binaries: `api` (the default entrypoint) and `seed`.

- It is a static Go build on `gcr.io/distroless/static-debian12:nonroot`, so it has no shell or package manager and runs as a non-root user.
- `.dockerignore` keeps `.env` files and `.git` out of the build.

```sh
docker build -t secure-statement-delivery .

docker run --rm -p 8080:8080 --env-file .env \
  -e DATABASE_URL='postgres://statements:statements@host.docker.internal:5432/statements?sslmode=disable' \
  -v ~/.aws:/home/nonroot/.aws:ro \
  secure-statement-delivery

docker run --rm --env-file .env -e DATABASE_URL=... \
  --entrypoint /usr/local/bin/seed secure-statement-delivery
```

`host.docker.internal` reaches a database on your machine from Docker Desktop. On Linux, add `--add-host=host.docker.internal:host-gateway`.

## 5. Run without Docker

You still need a PostgreSQL. The simplest way is the compose one: `make up`, which runs `docker compose up -d postgres`. Your own server works too: create a database and point `DATABASE_URL` at it.

```sh
make up            # PostgreSQL on localhost:${POSTGRES_PORT:-5432}
make seed          # go run ./cmd/seed: migrate, then create the demo user
make run-api       # go run ./cmd/api: listens on :8080
```

Both commands load `.env` (and `.env.development`, if present) from the current directory. Variables already set in your shell take precedence. `make build` writes the binaries to `bin/`.

## 6. Try it: log in, request and download a statement

Use the Insomnia collection in [`docs/insomnia/secure-statement-delivery.json`](docs/insomnia/secure-statement-delivery.json). It has every endpoint, ready to send, with the demo user's credentials filled in. These steps work the same whichever way you started the API.

### 6.1 Import the collection

1. In Insomnia, choose **Import**, then select `docs/insomnia/secure-statement-delivery.json`. It opens as the collection **Secure Statement Delivery API**, with four folders: Health, Auth, Accounts & user, and Statements.
2. Open the **Base Environment**. Check `base_url` is `http://localhost:8080`, and set `start_date` and `end_date` (`YYYY-MM-DD`) to the range you want:
   - both dates are included in the statement
   - `end_date` can't be in the future
   - the range can be at most 3 years

The other variables start empty. Requests fill them in as you go:

| Variable | Saved by |
|---|---|
| `access_token`, `refresh_token` | **Login** and **Refresh tokens** |
| `account_id` | **List accounts**: the current account, `62000000001`. To use another account, paste its `id` here |
| `statement_id` | **1. Request a statement** |
| `download_url` | **3. Create a download link** |

### 6.2 Request and download a statement

Send these in order:

| # | Request | What you should see |
|---|---|---|
| 1 | **Auth → Login** | `200` with an `access_token`. It lasts 15 minutes; send Login again when requests return `401` |
| 2 | **Accounts & user → List accounts** | `200` with three accounts: current `62000000001`, savings `62000000002` and credit `62000000003`, each with 25,000 to 50,000 transactions |
| 3 | **Statements → 1. Request a statement** | `202` with `"status": "pending"` and a `Location` header |
| 4 | **Statements → 2. Get statement status** | Send again until `"status": "ready"`, usually a second or two. The PDF is now in your bucket under `statements/<user-id>/<account-id>/<statement-id>.pdf` |
| 5 | **Statements → 3. Create a download link** | `200` with a presigned `url`. Open it in a browser within 5 minutes to download the PDF |
| 6 | **Statements → 4. Download history** | One entry per link issued, with the time, IP and user agent |

If step 4 shows `"status": "failed"`, the `error_message` and `docker compose logs api` explain why. The usual cause is S3 permissions (see section 2.2).

### 6.3 Other things to try

- **Send 1. Request a statement again** with the same dates. You get the same statement back, with `200` once it is ready, rather than a new one. A new PDF is only generated if new transactions arrive in that range, or the previous PDF expires (30 days).
- **Change `end_date` by one day** and request again. That is a different range, so a new statement is generated.
- **Set `start_date` more than 3 years before `end_date`**, or `end_date` in the future. Expect `400 validation_failed`, with the problem in `details`.
- **Enable the `Idempotency-Key` header** on 1. Request a statement. Retries with the same key return the same statement.
- **3. Create a download link with a body** `{"expires_in_seconds": 900}` gives a 15-minute link, the maximum.
- **Auth → Refresh tokens** issues a new token pair and saves it. Each refresh token works only once. If an old one is presented again, the API treats it as stolen: it returns `401` and revokes the whole session.
- **Auth → Logout**, then any other request: `401` until you log in again.

Every error has the same shape: `{"code", "message", "request_id", "details"?}`.

## 7. Run the tests

```sh
make test          # go test ./...
```

The unit tests need nothing else. The migration test needs a **disposable** PostgreSQL database, because it drops and recreates the `public` schema. It is skipped unless `TEST_DATABASE_URL` is set:

```sh
make up
docker compose exec postgres createdb -U statements statements_test
TEST_DATABASE_URL='postgres://statements:statements@localhost:5432/statements_test?sslmode=disable' \
  go test ./internal/database -v
```

Never point `TEST_DATABASE_URL` at a database you care about.

## 8. Configuration reference

All configuration is through environment variables. For local runs they can also come from `.env` (see [`.env.example`](.env.example)). If anything is missing or invalid, the API refuses to start and lists every problem at once.

| Variable | Default | Description |
|---|---|---|
| `DATABASE_URL` | required | PostgreSQL connection string |
| `S3_BUCKET` | required | Private bucket for the PDFs |
| `JWT_SIGNING_KEY` | required | HS256 key, at least 32 bytes |
| `AWS_REGION` | `eu-west-1` | Region of the bucket |
| `AWS_PROFILE` / `AWS_ACCESS_KEY_ID`… | — | Standard AWS SDK credentials. On Fargate, the task role is used instead |
| `HTTP_ADDR` | `:8080` | Listen address |
| `JWT_ISSUER` | `secure-statement-delivery` | `iss` claim |
| `ACCESS_TOKEN_TTL` | `15m` | Access token lifetime |
| `REFRESH_TOKEN_TTL` | `168h` | Refresh token lifetime |
| `TRUSTED_PROXIES` | empty | Comma-separated CIDRs allowed to set `X-Forwarded-For`, such as the VPC CIDR behind an ALB. Empty means the socket address is used |
| `BANK_NAME` | `Secure Statement Bank` | Printed on the PDFs |
| `STATEMENT_RETENTION` | `720h` | How long a generated PDF stays downloadable |
| `STATEMENT_REQUESTS_PER_HOUR` | `30` | Maximum new statements per customer per hour |
| `WORKER_CONCURRENCY` | `2` | PDF generation workers per instance |
| `ENV_FILE` | — | Load only this dotenv file instead of `.env` / `.env.development` |
| `POSTGRES_PORT` | `5432` | Compose only: the host port for PostgreSQL |

## 9. Deploying to AWS Fargate

The image used in production is the same one used locally.

```sh
make docker-build                    # docker buildx build --platform linux/amd64 -t secure-statement-delivery .
```

Tag the image and push it to ECR. In the ECS task definition:

- **Health check:** set the container health check to `["CMD", "/usr/local/bin/api", "healthcheck"]`. ECS ignores the Dockerfile's `HEALTHCHECK`, and the image has no `curl`. Point the load balancer's target group at `/health`, or at `/health/ready` to include the database and S3.
- **Credentials:** grant S3 access through the **task role**, using the policy from section 2.2. Don't set AWS keys.
- **Secrets:** pass `DATABASE_URL` and `JWT_SIGNING_KEY` as ECS secrets from Secrets Manager or SSM, not as plain environment variables.
- **Proxies:** set `TRUSTED_PROXIES` to the VPC CIDR so client IPs come from the ALB's `X-Forwarded-For`.
- **Shutdown:** keep the default 30-second stop timeout. On `SIGTERM`, the API stops accepting requests and gives in-flight PDFs up to 25 seconds to finish. Any it doesn't finish are picked up again by another task.
- **Migrations:** these run on startup, and several tasks can start at once safely because they take turns on a PostgreSQL advisory lock.
- **Demo data:** don't run `seed` against production.

## 10. Troubleshooting

| Symptom | Cause and fix |
|---|---|
| `Bind for 0.0.0.0:5432 failed: port is already allocated` | Something else is using 5432. Set `POSTGRES_PORT=55432` in `.env`; for `go run`, also update `DATABASE_URL` |
| `api` exits with `config: S3_BUCKET is required; …` | `.env` is missing or incomplete. Compose reads `.env` from the repository root, or use `docker compose --env-file <file> up` |
| `/health/ready` reports S3 as failing, or statements end up `failed` | Check the credentials and bucket: `aws s3 ls s3://$S3_BUCKET --profile $AWS_PROFILE`. Then check the region matches the bucket and the policy in section 2.2 is attached |
| SSO profile works on the host but not in the container | The container mounts `~/.aws` read-only and can't refresh an expired SSO session. Run `aws sso login --profile <name>` on the host, then `docker compose restart api` |
| `401` on every call | The access token expired after 15 minutes. Send **Auth → Login** again |
| `429` on login | Per-IP rate limit, or the account is locked for 15 minutes after 5 failed attempts |
| `The demo user … already exists. Nothing changed.` | Expected on later runs. Use `docker compose run --rm seed -reset` (or `go run ./cmd/seed -reset`) to start over |
| The download link returns `AccessDenied` / `Request has expired` | The link is older than 5 minutes. Send **3. Create a download link** again |

## 11. Project layout

```
cmd/
  api/            HTTP server entrypoint (and the `api healthcheck` subcommand)
  seed/           demo data loader
internal/
  account/        account endpoints
  audit/          security events and download audit
  auth/           passwords, tokens, sessions, auth middleware
  config/         environment and dotenv loading
  database/       pgx pool, migrator, embedded SQL migrations
  health/         liveness and readiness
  httpx/          JSON binding, errors, pagination helpers
  middleware/     request ID, logging, recovery, security headers, rate limiting
  pdf/            statement PDF layout
  seed/           demo data generator
  server/         router and wiring
  statement/      statement requests, generation, sweeper, download links
  storage/        S3 client
  user/           profile endpoint
  worker/         in-process worker pool
infrastructure/   AWS infrastructure code (separate Go module)
docs/             endpoint specification, Insomnia collection (docs/insomnia/)
Dockerfile, compose.yaml, Makefile
```
