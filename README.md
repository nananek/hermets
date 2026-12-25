# hermets

Alpine Cloud Init イメージに Hermes 実行用の `agent`、ネットワーク制御用の `gatekeeper`、Ansible 実行用の `maintainer` をセットアップし、Pure-Go の単一バイナリ `hermets-gatekeeper` で外向き通信と MCP の認証情報を制御するための Ansible プレイブック集です。

`agent` は非特権ユーザーとして動かし、直接のインターネット接続を nftables で遮断します。`hermets-gatekeeper` は Unix ドメインソケットで MCP を提供し、Hermes からの通信申請を Discord bot のボタン承認へ回します。恒常的に使う MCP エンドポイントは事前許可リストに登録し、`Authorization: Bearer HERMETS_REPLACE_THIS` をゲートキーパーの MITM プロキシで実際のトークンへ書き換えます。Hermes は実際の Bearer トークンを見ません。

## 構成

```text
Hermes (agent, UID 2001)
  ├─ Unix socket /run/hermets-gatekeeper/mcp.sock
  │    └─ hermets-gatekeeper MCP: request_network_access 等
  ├─ HTTP(S)_PROXY 127.0.0.1:18080
  │    └─ hermets-gatekeeper proxy: 許可確認、MITM、Bearer 差し替え
  └─ tailscaled (Tailscale ノード hermets-agent)

hermets-gatekeeper (gatekeeper, CAP_NET_ADMIN)
  ├─ Discord bot: 許可ユーザーだけが許可・恒久許可・拒否・質問 (リテイク) を選べる
  ├─ tsnet: Tailscale ノード hermets-gatekeeper (上の tailscaled とは別ノード)
  │    └─ auth key がなければログイン URL で認証
  ├─ nftables: agent UID の外向き通信を loopback / tailnet / 許可 DNS に限定
  └─ state: /var/lib/hermets-gatekeeper/grants.json、tailscale-status.json
```

主なコンポーネントは次のとおりです。

- `cmd/hermets-gatekeeper` と `internal/`: Discord 認可、Unix socket MCP、tsnet、nftables ルール生成、認証情報を差し替える MITM プロキシ
- `ansible/`: Alpine Cloud Init イメージ向けの Ansible ロール、OpenRC サービス、設定テンプレート
- `cloud-init/`: `maintainer` を SSH 公開鍵と sudo 付きで作る cloud-config の例
- `examples/config.example.yaml`: `hermets-gatekeeper` の設定例
- `docs/`: 認可、認証情報差し替え、セキュリティ、パッケージ、設計判断

## セットアップ手順

### 1. バイナリをビルドする

Go 1.27.4 以上が必要です。`tailscale.com` の最新版が Go 1.27 系を要求します。

```sh
make release
make release-rga
```

`make release` は `dist/hermets-gatekeeper-linux-amd64` と `dist/hermets-gatekeeper-linux-arm64` を、`make release-rga` は `dist/rga-linux-amd64` と `dist/rga-linux-arm64` を作ります。`make release-rga` は Docker の `golang:1.27.4` を使い、`nananek/remote-gpg-agent` の固定コミットを取得してクライアント `rga` をビルドします。手元のチェックアウトを使う場合は `RGA_SOURCE_DIR=/path/to/remote-gpg-agent make release-rga` を実行します。Docker を使う場合は `make docker-release DOCKER_ARGS="--net=host -e GOPROXY=..."` のように実行します。`DOCKER_ARGS` に環境固有のプロキシ設定を渡せます。

### 2. Alpine Cloud Init イメージを起動する

`cloud-init/user-data.example.yaml` の SSH 公開鍵を差し替え、seed ISO を作って Alpine Cloud Init イメージを起動します。手順は [cloud-init/README.md](cloud-init/README.md) にあります。この段階で `maintainer` が作られ、SSH 公開鍵と `NOPASSWD` の sudo が使えるようになります。

### 3. インベントリと Vault を用意する

```sh
cd ansible
cp inventory/hosts.yml.example inventory/hosts.yml
cp group_vars/all/vault.yml.example group_vars/all/vault.yml
# vault.yml の REPLACE_* を埋める
ansible-vault encrypt group_vars/all/vault.yml
ansible-galaxy collection install -r requirements.yml
```

`vault.yml` には次の値を入れます。

- Discord bot token、投稿先チャンネル ID、承認できる Discord ユーザー ID
- remote-gpg-agent の URL、CA 証明書、クライアント証明書、秘密鍵、署名鍵 fingerprint
- (任意) Hermes が使うホスト側 `tailscaled` の Tailscale auth key
- 恒常的に許可するドメイン `hermets_persistent_allow_domains`
- 資格情報を差し替える MCP エンドポイント `hermets_credentials`
- Hermes の MCP サーバー設定 `hermets_mcp_servers`

`hermets_gatekeeper_tailscale_authkey` は省略できます。空の場合は初回起動時に tsnet ノードのログイン URL がログと `/var/lib/hermets-gatekeeper/tailscale-status.json` に出力されるので、ブラウザで開いて認証します。`hermets_agent_tailscale_authkey` も省略でき、空の場合はホスト側 `tailscaled` の自動接続をスキップします。無人構築したい場合だけ auth key を設定してください。

### 4. プレイブックを実行する

```sh
cd ansible
ansible-playbook -i inventory/hosts.yml site.yml --ask-vault-pass
```

プレイブックは次の順に適用します。

1. APK リポジトリと基本パッケージを整える
2. `hermets` 共有グループ、`maintainer`、`agent`、`gatekeeper` を作る
3. 依頼されたパッケージと提案パッケージをインストールする
4. CA を生成し、設定、秘密ファイル、OpenRC サービス、nftables ルールを配置して `hermets-gatekeeper` を起動する
5. ホストの Tailscale を `hermets-agent` ノードとして接続する
6. `agent` にプロキシ環境変数、CA 信頼、MCP 設定例、DNS 設定を入れる
7. `agent` に `rga` クライアント、証明書、クライアント設定、git 署名ラッパーを入れる
8. 公式インストーラーで Hermes Agent を `agent` ユーザーとして導入する
9. 初回のみ Vault の `hermets_mcp_servers` から Hermes の `~/.hermes/config.yaml` に `mcp_servers` を反映する

ゲートキーパーの tsnet ノードを URL 認証にする場合、プレイブック後にログイン URL を確認してブラウザで開きます。

```sh
sudo jq -r '.state, .auth_url' /var/lib/hermets-gatekeeper/tailscale-status.json
```

認証が終わると state が `Running` になり、`auth_url` は消えます。`sudo hermets-gatekeeper ts-status --config /etc/hermets-gatekeeper/config.yaml` でも状態を確認できます。

プレイブックは最後に公式インストーラーで Hermes Agent 本体を `agent` ユーザーとして導入します。配置先は `agent` の `~/.hermes/hermes-agent`、コマンドは `~/.local/bin/hermes` です。インストール完了マーカー `.hermes-bootstrap-complete` があれば再実行時はスキップするため、以降の更新は `agent` が `hermes update` で自律的に行えます。初回の導入と設定が終わったあと、プレイブックは `~/.hermes` 配下を変更しません。Webapp の設定や MCP 登録を `agent` 側で変更しても、再実行で上書きされません。インストールと更新の通信はゲートキーパーのプロキシを通り、`hermets_hermes_update_allow_domains` の恒常許可ドメインを使います。

Hermes 本体は OpenRC サービス `hermes-gateway` として登録し、自動起動するようにしています。`agent` ユーザーで `/etc/hermets-agent/env` を読み込んで `hermes gateway run --external-supervisor` を `supervise-daemon` 配下で動かします。状態確認は `sudo rc-service hermes-gateway status`、ログは `/var/log/hermes-gateway/current.log` です。Hermes Webapp は初回に既定で有効化し、`127.0.0.1:9120` で待ち受ける設定を入れます (`hermets_hermes_webapp_enabled` / `hermets_hermes_webapp_host` / `hermets_hermes_webapp_port`)。リバースプロキシや Tailscale Serve 経由で `https://hermes.<tailnet>.ts.net` のような Host で見る場合は、初回設定として `hermets_hermes_webapp_public_url` にその URL を設定するか、導入後に `agent` で `hermes config set webapp.public_url <URL>` を実行してください。初回は Webapp bundle も自動ビルドします。

既定では Chromium のダウンロードを省くため `--skip-browser` を付けます。ブラウザツールも入れる場合は `hermets_hermes_skip_browser: false` にしてください。セットアップウィザードはスキップするので、API キーやモデルは後から `sudo -u agent -H sh -lc 'hermes setup'` で設定します。

Hermes を起動する前に `/etc/hermets-agent/env` を読み込ませてください。`agent` のログインシェルでは `~/.profile` から自動で読み込まれます。MCP の実設定は初回に `~/.hermes/config.yaml` へ反映され、`/etc/hermets-agent/examples/mcp-servers.example.yaml` に設定例があります。`hermets_mcp_servers` の HTTP サーバーに `credential` を付けると、ゲートキーパーの恒常許可とヘッダー差し替えも同時に設定されます。2 回目以降の実行では `~/.hermes/config.yaml` は変更されません。詳細は [docs/mcp.md](docs/mcp.md) を参照してください。

remote-gpg-agent の詳細は [docs/remote-gpg-agent.md](docs/remote-gpg-agent.md) を参照してください。`agent` の `git commit -S` は `~/.local/bin/rga-gpg-sign` から `rga gpg-compat` を呼び、PWA の承認で署名します。クライアント証明書と秘密鍵は Vault から配置し、`~/.config/remote-gpg-agent/` 配下を `0600` で保持します。

## 動作確認

対象ホストで次を確認します。

```sh
sudo rc-service hermets-gatekeeper status
sudo rc-service hermes-gateway status
sudo /opt/hermets-gatekeeper/bin/hermets-gatekeeper check-config \
  --config /etc/hermets-gatekeeper/config.yaml
sudo /opt/hermets-gatekeeper/bin/hermets-gatekeeper ts-status \
  --config /etc/hermets-gatekeeper/config.yaml
tailscale status
sudo nft list table inet hermets
```

`agent` から直接インターネットへ出られないこと、Hermes が `request_network_access` を呼ぶと Discord に承認ボタンが出ること、許可後に `HTTPS_PROXY=http://127.0.0.1:18080` 経由で対象ドメインへ接続できることを確認します。

ゲートキーパーの tsnet ノードが認証済みになると、Web コンソールを開けます。tailnet で MagicDNS と HTTPS を有効にしていれば `https://hermets-gatekeeper/` (tsnet の 443) を使えます。`http://hermets-gatekeeper/` (80) は同じ URL の HTTPS にリダイレクトされ、従来の `http://hermets-gatekeeper:8080/` も残しています。Tailscale 状態、承認待ち、有効な許可、恒常許可ドメイン、認証情報差し替えルートを確認できます。許可の承認は Discord だけで行い、コンソールは状態表示と有効な許可の取り消しだけを提供します。

```sh
sudo -u agent -H sh -lc 'hermes --version'
sudo -u agent -H sh -lc 'hermes update'
sudo -u agent -H sh -lc 'rga ping'
sudo -u agent -H sh -lc 'git config --global --get gpg.program'
```

## パッケージ

依頼されたパッケージとして `tailscale`、`samba-client`（`smbclient` を提供）、`bubblewrap`、`git`、`openssh`、`gnupg`、`sudo`、`vim` を入れます。追加で `socat`（Unix socket MCP を stdio にブリッジするため）、`nftables`、`libcap`（`setcap`/`getcap`）、`openresolv`、`ca-certificates`、`curl`、`jq`、`bash`、`python3`、`py3-pip`、`rsync`、`unzip`、`ripgrep`、`ffmpeg`、`xz`、`build-base`、`linux-headers`、`libffi-dev`、`openssl-dev`、`gcompat`、`libstdc++`、`nodejs`、`npm` を入れ、Python を使うため `uv` も pip で導入します。理由と追加候補は [docs/packages.md](docs/packages.md) にまとめています。

## セキュリティ上の前提

- `agent` はループバック、Tailscale の CGNAT 範囲、許可した DNS サーバー以外へ直接接続できません。
- Discord の承認は `hermets_discord_allowed_user_ids` に登録したユーザーだけが実行できます。承認は既定で短時間の期限付きになり、承認者が「Approve persistently」を押して確認モーダルで `PERSIST` を入力すると期限なしの許可になります。恒久許可を選ぶのは承認者だけで、Hermes 側の申請には永続フラグはありません。判断を保留して質問を返すこともできます。
- 恒常的に使う MCP は `hermets_persistent_allow_domains` と `hermets_credentials` に明示的に登録します。実際のトークンは `/etc/hermets-gatekeeper/secrets/` の `gatekeeper` 所有 `0600` ファイルにあり、`agent` から読めません。
- `hermets-gatekeeper` バイナリは `root:gatekeeper` の `0750` で、`CAP_NET_ADMIN` を付与します。`agent` は実行できません。
- Hermes が使う `tailscaled` と、`hermets-gatekeeper` に埋め込んだ tsnet は別ノードです。tsnet のログイン URL は `0600 gatekeeper:gatekeeper` の状態ファイルとサービスログだけに出力し、`agent` 向け MCP には返しません。
- Hermes の自律更新のため、`hermets_hermes_update_allow_domains` のドメイン（GitHub、PyPI、Node.js、npm など）をプロキシ経由で恒常許可します。不要ならリストを空にしてください。
- Web コンソールは tailnet 内向けに HTTPS `:443`、HTTP→HTTPS リダイレクト `:80`、互換用の HTTP `:8080` で待ち受けます。tailnet の誰でも状態を閲覧し、有効な許可を取り消せます。tailnet の ACL で閲覧者を絞ってください。
- DNS 解決は許可した DNS サーバーへのクエリを許します。DNS トンネリングまで防ぐものではありません。詳細と制約は [docs/security.md](docs/security.md) を読んでください。

## ドキュメント

- [docs/architecture.md](docs/architecture.md): コンポーネント、通信経路、ユーザー権限
- [docs/authorization.md](docs/authorization.md): Discord 認可、MCP ツール、許可の期限と永続化
- [docs/credential-injection.md](docs/credential-injection.md): Bearer プレースホルダー差し替えと MITM の仕組み
- [docs/remote-gpg-agent.md](docs/remote-gpg-agent.md): remote-gpg-agent クライアントの設定と git 署名
- [docs/mcp.md](docs/mcp.md): Vault から生成する Hermes の MCP 設定
- [docs/deployment.md](docs/deployment.md): デプロイ、検証、更新、ロールバック
- [docs/security.md](docs/security.md): 脅威モデル、守れる境界、残る制約
- [docs/packages.md](docs/packages.md): インストールパッケージと提案
- [docs/decisions.md](docs/decisions.md): 設計判断と却下した案
