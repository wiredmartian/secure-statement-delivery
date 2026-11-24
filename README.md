# Secure Statement Delivery API

A Go (Gin) service that lets bank customers request PDF statements for an account and date range, then download them through short-lived, audited links.

- **Auth:** email and password (Argon2id), JWT access tokens, rotating refresh tokens with reuse detection, login lockout.
- **Statements:** any range up to 3 years. PDFs are generated in the background by an in-process worker pool and stored in a private S3 bucket. Repeat requests for the same range reuse the existing PDF unless new transactions have arrived.
- **Downloads:** presigned S3 URLs, valid for 5 minutes by default (15 at most). Every link issued is audited.
- **Storage:** PostgreSQL. Migrations are embedded in the binary and applied on startup.

The endpoint specification is in [`docs/`](docs/).

## 1. Prerequisites

| Tool | Needed for |
|---|---|
| Docker with Compose v2 | Running the stack |
| An AWS account and the AWS CLI | The S3 bucket |
| [Insomnia](https://insomnia.rest/download) | Trying the API |
| Go 1.27.1+ | Running the tests |
| `openssl` | Generating a signing key |

PDFs are stored in a **real S3 bucket in your own AWS account**; there is no local S3 emulator. PostgreSQL and the API run locally.

## 2. Set up AWS

Create a private S3 bucket, then add a lifecycle rule. **The lifecycle rule is what deletes PDFs; the API never does.** Its expiry must be at least one day longer than `STATEMENT_RETENTION` (30 days by default), or S3 could delete a PDF while its statement is still downloadable.

```sh
aws s3api put-bucket-lifecycle-configuration --bucket "$S3_BUCKET" --lifecycle-configuration '{
  "Rules": [{"ID": "expire-statements", "Status": "Enabled",
             "Filter": {"Prefix": "statements/"}, "Expiration": {"Days": 31}}]
}'
```

The API uses the standard AWS credential chain. Locally, use either a named profile (`AWS_PROFILE`; run `aws sso login --profile <name>` first if it uses SSO) or access keys (`AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, and `AWS_SESSION_TOKEN` for temporary credentials). They need this policy:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": ["s3:PutObject", "s3:GetObject"],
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

`s3:ListBucket` is for the readiness check (`HeadBucket`). Objects are encrypted with SSE-S3.

## 3. Configure

```sh
git clone <this repository>
cd secure-statement-delivery
cp .env.example .env
```

Set these in `.env`, which is git-ignored:

| Variable | Value |
|---|---|
| `S3_BUCKET` | Your bucket |
| `AWS_REGION` | The bucket's region |
| `AWS_PROFILE` | Your profile name, or leave it empty and set `AWS_ACCESS_KEY_ID` / `AWS_SECRET_ACCESS_KEY` |
| `JWT_SIGNING_KEY` | Output of `openssl rand -base64 48` |

If port 5432 is already in use on your machine, also set `POSTGRES_PORT=55432`.

## 4. Run

```sh
docker compose up --build
```

This starts three containers in order:

1. **postgres**: PostgreSQL 17, with data in a named volume.
2. **seed**: applies the migrations, creates a demo user (`demo@example.com` / `correct-horse-statement-42`) with three accounts of 25,000 to 50,000 transactions each over three years, then exits. It does nothing if the demo user already exists.
3. **api**: the service on <http://localhost:8080>, started once seeding has finished.

Check it's up:

```sh
curl -s localhost:8080/health          # the process is running
curl -s localhost:8080/health/ready    # the database and the S3 bucket are reachable
```

If S3 shows as unreachable, check the bucket name, region, credentials and policy from sections 2 and 3.

Useful commands:

```sh
docker compose logs -f api             # follow the API's JSON logs
docker compose run --rm seed -reset    # wipe the demo data and seed again
docker compose down -v                 # stop and delete the database volume
```

## 5. Try it

Import [`docs/insomnia/secure-statement-delivery.json`](docs/insomnia/secure-statement-delivery.json) into Insomnia. In its **Base Environment**, check `base_url` is `http://localhost:8080` and set `start_date` and `end_date` (`YYYY-MM-DD`; inclusive, not in the future, at most 3 years apart). After-response scripts save the tokens and IDs into the environment as you go.

Send these in order:

| # | Request | What you should see |
|---|---|---|
| 1 | **Auth → Login** | `200` with an `access_token`. It lasts 15 minutes; send Login again when requests return `401` |
| 2 | **Accounts → List accounts** | `200` with three accounts. The current account (`62000000001`) is saved as `account_id`; paste another `id` there to use that account |
| 3 | **Statements → 1. Request a statement** | `202` with `"status": "pending"` |
| 4 | **Statements → 2. Get statement status** | Send again until `"status": "ready"`, usually within a few seconds |
| 5 | **Statements → 3. Create a download link** | `200` with a presigned `url`. Open it in a browser within 5 minutes to download the PDF |
| 6 | **Statements → 4. Download history** | One entry per link issued |

If a statement ends up `failed`, `docker compose logs api` shows why; the usual cause is S3 permissions.

Also worth trying:

- **Request the same range again.** You get the same statement back rather than a new one, until new transactions arrive in that range or the PDF expires.
- **Ask for more than 3 years**, or an end date in the future: `400 validation_failed`, with the problem in `details`.
- **Reuse a refresh token.** Each one works once; presenting an old one is treated as theft, returns `401` and revokes the whole session.

Every error has the same shape: `{"code", "message", "request_id", "details"?}`.

## 6. Run the tests

```sh
make test    # go test ./...
```

The migration test needs a **disposable** database, because it drops and recreates the `public` schema. It is skipped unless `TEST_DATABASE_URL` is set:

```sh
docker compose up -d postgres
docker compose exec postgres createdb -U statements statements_test
TEST_DATABASE_URL='postgres://statements:statements@localhost:5432/statements_test?sslmode=disable' \
  go test ./internal/database -v
```

## 7. Configuration

All configuration comes from environment variables; locally, also from `.env`. If anything is missing or invalid, the API refuses to start and lists every problem.

| Variable | Default | Description |
|---|---|---|
| `DATABASE_URL` | required | PostgreSQL connection string |
| `S3_BUCKET` | required | Private bucket for the PDFs |
| `JWT_SIGNING_KEY` | required | HS256 key, at least 32 bytes |
| `AWS_REGION` | `eu-west-1` | Region of the bucket |
| `HTTP_ADDR` | `:8080` | Listen address |
| `JWT_ISSUER` | `secure-statement-delivery` | `iss` and `aud` claim |
| `ACCESS_TOKEN_TTL` | `15m` | Access token lifetime |
| `REFRESH_TOKEN_TTL` | `168h` | Refresh token lifetime |
| `TRUSTED_PROXIES` | empty | CIDRs allowed to set `X-Forwarded-For`, such as the VPC CIDR behind an ALB |
| `BANK_NAME` | `Secure Statement Bank` | Printed on the PDFs |
| `STATEMENT_RETENTION` | `720h` | How long a PDF stays downloadable. Keep the S3 lifecycle rule at least a day longer |
| `STATEMENT_REQUESTS_PER_HOUR` | `30` | New statements per customer per hour |
| `WORKER_CONCURRENCY` | `2` | PDF generation workers per instance |
| `POSTGRES_PORT` | `5432` | Compose only: host port for PostgreSQL |

## 8. Deploying to AWS Fargate

Production runs the same image. On AWS:

- **AWS access** comes from the **ECS task role**; no access keys are configured.
- **The database** is **Amazon RDS for PostgreSQL**.
- **`DATABASE_URL`, `JWT_SIGNING_KEY` and `JWT_ISSUER`** come from **Secrets Manager**, injected by ECS when a task starts. Everything else is a plain environment variable in the task definition.
- **Logs** go to **CloudWatch Logs**, one JSON line per request.

![AWS deployment architecture](docs/aws-deployment-architecture.png)

The editable source is [`docs/aws-architecture.drawio`](docs/aws-architecture.drawio).

### 8.1 Build and push the image

```sh
ACCOUNT_ID=$(aws sts get-caller-identity --query Account --output text)
REGION=af-south-1
REPO=$ACCOUNT_ID.dkr.ecr.$REGION.amazonaws.com/secure-statement-delivery
TAG=$(git rev-parse --short HEAD)

aws ecr get-login-password --region $REGION | docker login --username AWS --password-stdin $ACCOUNT_ID.dkr.ecr.$REGION.amazonaws.com
docker buildx build --platform linux/amd64 -t $REPO:$TAG --push .    # linux/arm64 for Graviton
```

Deploy by the commit tag, not `latest`.

### 8.2 Secrets

Create one JSON secret holding the three sensitive values:

```sh
read -rs DATABASE_URL    # paste it; not echoed or saved in shell history

aws secretsmanager create-secret --name secure-statement-delivery/app \
  --secret-string "$(jq -n --arg db "$DATABASE_URL" --arg key "$(openssl rand -base64 48)" \
      '{DATABASE_URL: $db, JWT_SIGNING_KEY: $key, JWT_ISSUER: "secure-statement-delivery"}')"
unset DATABASE_URL
```

- **`DATABASE_URL`** is `postgres://<user>:<password>@<rds-endpoint>:5432/<db>?sslmode=require`, for an application user with rights only on its own database. URL-encode the password if it contains `@`, `:` or `/`. RDS's own managed secret holds a username and password, not a URL, so it can't be used directly.
- **`sslmode=require`** encrypts the connection. Verifying the certificate (`verify-full`) would need the RDS CA bundle added to the image.
- **Secrets are read at task start**, so after changing one, run `aws ecs update-service --force-new-deployment`.

### 8.3 IAM roles

**Task execution role** (used by ECS to start the task): the managed policy `AmazonECSTaskExecutionRolePolicy`, plus read access to the secret, and `kms:Decrypt` if the secret uses a customer-managed key:

```json
{
  "Version": "2012-10-17",
  "Statement": [{
    "Effect": "Allow",
    "Action": "secretsmanager:GetSecretValue",
    "Resource": "arn:aws:secretsmanager:REGION:ACCOUNT_ID:secret:secure-statement-delivery/app-*"
  }]
}
```

**Task role** (used by the application): the S3 policy from section 2, and nothing else.

## 9. Project layout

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
  httpx/          JSON binding, error responses, date type
  middleware/     request ID, logging, recovery, security headers, rate limiting
  pdf/            statement PDF layout
  seed/           demo data generator
  server/         router and wiring
  statement/      statement requests, generation, sweeper, download links
  storage/        S3 client
  worker/         in-process worker pool
infrastructure/   AWS infrastructure code (separate Go module)
docs/             endpoint specification, architecture diagram, Insomnia collection
Dockerfile, compose.yaml, Makefile
```
