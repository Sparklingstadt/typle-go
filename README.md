# typle-go

[![CI](https://github.com/Sparklingstadt/typle-go/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/Sparklingstadt/typle-go/actions/workflows/ci.yml)

[typle-r](https://github.com/Sparklingstadt/typle-r)（v2.68.1）のバックエンドを Go に置き換えたものです。画面は typle-r と同じ Next.js のままで、API とログインだけを Go のサーバーが受け持ちます。typle-r が v2.46.10 まで取っていた「Next.js が画面、Go が `/api`」の形に戻したものです。

| 部分 | 場所 | 中身 |
|---|---|---|
| 画面 | `src/`・`public/`（Next.js） | typle-r の `src` から `src/app/api` と `src/server` を除いたもの。`next.config.mjs` が `/api` のすべてを Go へ転送する |
| API とログイン | `server/`（Go） | typle-backends の Go（typle-r v0.37.0 からの旧 Go バックエンドの流れ）を土台に、ログインを足したもの |
| DB | `db/migrations` | typle-r と同じ PostgreSQL の表（写し） |

## Go が答えるパス

| パス | 内容 |
|---|---|
| `GET /api/health` | DB につながるか |
| `GET・PUT /api/workspace` | 単語リスト・パック・端末・関心の読み込みと、`revision` による保存（409） |
| `POST・DELETE /api/workspace/records` | 練習の記録を1件ずつ足す・消す |
| `GET /api/auth/get-session` | ログイン中のユーザー（Better Auth と同じ形の JSON、未ログインは `null`） |
| `POST /api/auth/sign-in/social` | GitHub・Sparklingstadt ID のログインを始める（`{url, redirect}`）。ID トークンでの開始は断る |
| `GET /api/auth/callback/github`・`/callback/sid` | プロバイダーからの戻り。ユーザーとセッションを作り、`callbackURL` へ戻す。失敗は `?error=<code>` |
| `POST /api/auth/sign-out` | このブラウザーのログアウト |
| `POST /api/auth/sign-in/local`・`/sign-in/demo` | 開発用ログイン・デモアカウント（設定したときだけ） |
| `POST /api/account/signout-everywhere` | すべての端末からログアウト（デモアカウントは 403） |
| `GET /api/demo/reset` | デモアカウントを見本に戻す（`Authorization: Bearer <CRON_SECRET>`、`DEMO_LOGIN=1` のときだけ） |

ほかの `/api/auth/*` は typle-r と同じく 404 です。

### ログインを Better Auth と同じにしている点

- 画面は typle-r のまま Better Auth のクライアント（`better-auth/react`）を使います。Go がその呼ぶパスと答えの形に合わせています。
- 表は Better Auth の4つ（`typle_auth_users`・`typle_auth_accounts`・`typle_auth_sessions`・`typle_auth_verifications`）に、Better Auth と同じ規則で書きます。
  - ユーザーの ID は `github:<n>`・`sid:<sub>` で、アドレスは `<ID>@users.invalid`
  - ログインのたびに名前と画像をプロバイダーに合わせる（空の名前では変えない）
  - アカウントの行にプロバイダーのトークンは残さない
  - アカウントの行がほかのユーザーを指していれば（`sid:link`）、そのユーザーを開く
- Cookie `better-auth.session_token`（AUTH_URL が https なら `__Secure-` 付き）を `BETTER_AUTH_SECRET` で同じ形に署名します。そのため、同じ DB と秘密値なら、typle-r（Next.js）でしたログインと Go でしたログインは互いに通ります。
- Sparklingstadt ID は次のとおりです。
  - discovery、PKCE（S256）・state・nonce、クライアント認証は HTTP Basic
  - ID トークンは ID サーバーの鍵・`iss`・`aud`・`exp`・`nonce` で確かめる
  - `email_verified` が true でない ID と、`sub` が `[a-z0-9]{1,64}` でない ID は断る
  - ログアウトのあとは `typle-sid-relogin` を置き、次のログインで `prompt=login` を付ける
- GitHub は scope なし（PKCE 付き）です。名前はプロフィールの名前、空ならログイン名を使います。
- POST はすべて AUTH_URL と同じ Origin のときだけ受けます。state は DB と署名付き Cookie の両方で照らし合わせ、1回しか使えません。
- `/api/auth/get-session` の答えに、セッションのトークンは入れません（Better Auth は入れます）。画面は読まないうえ、トークンの Cookie は HttpOnly でスクリプトから読めないようにしてあるためです。
- Cookie キャッシュも typle-r と同じく使います。
  - API（`/api/workspace` など）は、キャッシュの間（既定300秒）セッションの行を読まずに答えます。
  - すべての端末からのログアウトはキャッシュを使いません。
- 回数制限も typle-r の Better Auth と同じです（アドレスとパスごと）。
  - 既定は10秒に100回
  - ログインの開始は1分に100回、デモのログインは1分に20回
  - セッションの読み取りは10秒に1000回
  - 超えたら 429 と `X-Retry-After` を返す

### デモアカウント

- 見本は `server/internal/workspace/demo.go` です（typle-r の `src/server/demoWorkspace.ts`・`src/lib/sampleLists.ts` の移植）。
  - 見本のリスト2つ、日本時間の今週と先週に置いた11回の練習、フォローした公式パック2つ、選び済みの関心
  - typle-r の TypeScript が書いた `tests/fixtures/demo-workspace.json` と同じになることを、テストで確かめています
- デモのログインで初めてユーザーを作ったときにも、見本を入れます。
- `GET /api/demo/reset` は、保存と同じく `revision` を進めて見本を書き、終わったセッションの行を消します。
- 毎日動かすには、スケジューラーから呼びます。typle-r は Vercel Cron で、毎日 19:00 UTC（日本時間 4:00）に呼んでいました。

```bash
curl -fsS -H "Authorization: Bearer $CRON_SECRET" https://<Go のサーバー>/api/demo/reset
```

## コマンド

| コマンド | 内容 |
|---|---|
| `npm run db:migrate`（`go run ./server/cmd/typle-migrate`） | `db/migrations` を `DIRECT_URL`（なければ `DATABASE_URL`）に流す。typle-r の `prisma migrate deploy` と同じく、表 `_prisma_migrations` に記録する。DB のほうが新しいとき（このコードにない移行がある）と、失敗した移行があるときは何も流さない |
| `npm run sid:link -- <sub> <アカウント>`（`go run ./server/cmd/typle-sid-link`） | Sparklingstadt ID を、ほかのログインのアカウントにひも付ける。断る条件と文言は typle-r の `scripts/sid-link.cjs` と同じ |

## 動かす

PostgreSQL に typle-r の表があること（`scripts/migrate-test-db.sh <DB の URL>` で空の DB に作れます）、Go 1.26 以上、Node.js 24 が要ります。

```bash
npm ci
```

```bash
cp .env.example .env.local
```

`.env.local` に `DATABASE_URL`・`BETTER_AUTH_SECRET` などを書きます（内容は `.env.example`）。

```bash
npm run dev
```

`npm run dev` は、Go のサーバー（`127.0.0.1:8081`）と `next dev`（`127.0.0.1:3000`）を一緒に起動し、どちらかが止まるともう片方も止めます。`http://localhost:3000` を開きます。Go だけなら `npm run dev:go`、Next.js だけなら `npm run dev:next` です。

本番では、Go のサーバー（`go build ./server/cmd/typle-web`、`PORT` で待ち受け）と Next.js（`npm run build && npm start`）を別々に動かし、Next.js には、ビルドのときに `TYPLE_API_URL`（Go の URL）を渡します（`TYPLE_API_URL=https://api.example.com npm run build`）。転送先は `next build` のときに決まり、`next start` のときには読みません。

## 本番で気を付けること

- **Go のサーバーを直接インターネットに出さない。** 受けるのは Next.js からの転送だけにします（`PORT` で待ち受けるときは、ネットワークの設定で Next.js からだけ届くようにします）。
- **Next.js の前に、`X-Forwarded-For` を付けるプロキシーを置く。** ロードバランサーや CDN のことです。
  - Go は、このヘッダーの最後の値（いちばん近いプロキシーが足したもの）を、クライアントのアドレスとして回数制限に使います。
  - Next.js は、クライアントが自分で付けた `X-Forwarded-For` をそのまま Go に渡します。そのため、前にプロキシーが無いと、アドレスを偽って回数制限をすり抜けられます。
- `BETTER_AUTH_SECRET` は長い乱数にします。ログインの Cookie の署名に使うので、漏れると誰のログインでも作れます。
- `CRON_SECRET` を知っていると、デモアカウントのデータを見本に戻せます。

## テスト

```bash
gofmt -l server && go vet ./... && go test ./...
```

DB を使うテスト（ログイン・保存・記録）は `TYPLE_TEST_DATABASE_URL` があるときだけ動きます。ログインのテスト（`server/internal/auth`）は偽の GitHub を相手に、ログイン・名前の追従・state の照合・ログアウト・すべての端末からのログアウト・断るべき要求を確かめ、作ったセッションで API が読めることも確かめます。

```bash
npm run typecheck && npm test
```

`npm test` は画面と `src/lib` の単体テストです（typle-r のテストのうち、`src/server` と Route Handler、Vercel・AWS へのデプロイを確かめるものは除きました）。

2026-11-28 に確かめたこと（手元の PostgreSQL 18）:
- `go test ./...`（DB あり）、`npm run typecheck`、`npm test`（556件）がすべて通る
- typle-r の E2E テスト（`tests/e2e`、Playwright）を、そのまま Go のサーバーの上で流して 364 件すべて通る
  - `npm run build && npm run test:e2e`
  - Next.js の本番ビルドと Go のサーバー（`127.0.0.1:8081`）を起動し、偽の Sparklingstadt ID を相手にする
  - 範囲は次のとおり
    - ゲストとアカウントの保存、409、記録
    - GitHub・Sparklingstadt ID・デモのログイン、すべての端末からのログアウト、Cookie キャッシュ
    - 公式パック、関心、端末、練習の各モード、ベスト記録
    - セキュリティヘッダー、画面のスクリーンショット
  - `DATABASE_URL` に、`npm run db:migrate` を流した空の DB を渡します
- ブラウザで `npm run dev` を動かし、開発用ログインからフォロー、練習、記録の保存、すべての端末からのログアウトまでを手で通した

- 本物の GitHub（手元用の OAuth App）で、`npm run dev` の `http://localhost:3000` からログインした
  - 2つのブラウザでログインでき、ユーザー・アカウント・セッションの行が Better Auth の規則どおりに書かれ、`/api/workspace` が読めた
  - 開始したブラウザとは別のブラウザに届いた戻りは `state_mismatch` で断った

本物の Sparklingstadt ID でのログインは試していません（E2E は偽のプロバイダーが相手です）。

## typle-r との違い

- セッションの Cookie キャッシュ（`better-auth.session_data`、300秒。`COOKIE_CACHE_SECONDS` で短くできる）は Go 独自の形式で、署名付きです。
  - Go が書いたものだけを読みます。typle-r の Better Auth が書いたものは読まずに、セッションの行を読みます。
  - Better Auth と違い、`/api/auth/get-session` は毎回セッションの行を読みます（キャッシュを使うのは API だけです）。
- 回数制限の数えは Go のプロセスごとです。Better Auth のメモリーの保存と同じで、サーバーを複数並べると台ごとに数えます。
- Prisma は使いません。移行と `sid:link` は Go のコマンドです。
- 画面のコードのコメントの一部は、typle-r の `src/server` を指したままです。
