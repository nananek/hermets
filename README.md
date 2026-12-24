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
  ├─ Discord bot: 許可ユーザーだけが Approve / Deny できる
  ├─ tsnet: Tailscale ノード hermets-gatekeeper (上の tailscaled とは別ノード)
  ├─ nftables: agent UID の外向き通信を loopback / tailnet / 許可 DNS に限定
  └─ state: /var/lib/hermets-gatekeeper/grants.json
```

主なコンポーネントは次のとおりです。

- `cmd/hermets-gatekeeper` と `internal/`: Discord 認可、Unix socket MCP、tsnet、nftables ルール生成、認証情報を差し替える MITM プロキシ
- `ansible/`: Alpine Cloud Init イメージ向けの Ansible ロール、OpenRC サービス、設定テンプレート
- `cloud-init/`: `maintainer` を SSH 公開鍵と sudo 付きで作る cloud-config の例
- `examples/config.example.yaml`: `hermets-gatekeeper` の設定例
- `docs/`: 認可、認証情報差し替え、セキュリティ、パッケージ、設計判断

## セットアップ手順

### 1. バイナリをビルドする

Go 1.26.3 以上が必要です。`tailscale.com` の最新版が Go 1.26 系を要求します。

```sh
make release
```

`dist/hermets-gatekeeper-linux-amd64` と `dist/hermets-gatekeeper-linux-arm64` ができます。Docker を使う場合は `make docker-release DOCKER_ARGS="--net=host -e GOPROXY=..."` のように実行します。`DOCKER_ARGS` に環境固有のプロキシ設定を渡せます。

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
- `hermets-gatekeeper` の tsnet ノード用 Tailscale auth key
- Hermes が使うホスト側 `tailscaled` の Tailscale auth key（tsnet とは別キー・別ノード）
- 恒常的に許可するドメイン `hermets_persistent_allow_domains`
- 資格情報を差し替える MCP エンドポイント `hermets_credentials`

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

Hermes 本体のインストールはこのリポジトリに含めません。`agent` ユーザーで Hermes を起動する前に `/etc/hermets-agent/env` を読み込ませてください。MCP 設定の例は `/etc/hermets-agent/examples/mcp-servers.example.json` に配置されます。

## 動作確認

対象ホストで次を確認します。

```sh
rc-service hermets-gatekeeper status
/opt/hermets-gatekeeper/bin/hermets-gatekeeper check-config \
  --config /etc/hermets-gatekeeper/config.yaml
tailscale status
nft list table inet hermets
```

`agent` から直接インターネットへ出られないこと、Hermes が `request_network_access` を呼ぶと Discord に承認ボタンが出ること、許可後に `HTTPS_PROXY=http://127.0.0.1:18080` 経由で対象ドメインへ接続できることを確認します。

## パッケージ

依頼されたパッケージとして `tailscale`、`samba-client`（`smbclient` を提供）、`bubblewrap`、`git`、`openssh`、`sudo`、`vim` を入れます。追加で `socat`（Unix socket MCP を stdio にブリッジするため）、`nftables`、`libcap`（`setcap`/`getcap`）、`openresolv`、`ca-certificates`、`curl`、`jq`、`bash`、`python3`、`py3-pip`、`rsync`、`unzip` も入れます。理由と追加候補は [docs/packages.md](docs/packages.md) にまとめています。

## セキュリティ上の前提

- `agent` はループバック、Tailscale の CGNAT 範囲、許可した DNS サーバー以外へ直接接続できません。
- Discord の承認は `hermets_discord_allowed_user_ids` に登録したユーザーだけが実行できます。承認は既定で短時間の期限付きになり、恒久承認は既定で無効です。
- 恒常的に使う MCP は `hermets_persistent_allow_domains` と `hermets_credentials` に明示的に登録します。実際のトークンは `/etc/hermets-gatekeeper/secrets/` の `gatekeeper` 所有 `0600` ファイルにあり、`agent` から読めません。
- `hermets-gatekeeper` バイナリは `root:gatekeeper` の `0750` で、`CAP_NET_ADMIN` を付与します。`agent` は実行できません。
- Hermes が使う `tailscaled` と、`hermets-gatekeeper` に埋め込んだ tsnet は別ノードです。
- DNS 解決は許可した DNS サーバーへのクエリを許します。DNS トンネリングまで防ぐものではありません。詳細と制約は [docs/security.md](docs/security.md) を読んでください。

## ドキュメント

- [docs/architecture.md](docs/architecture.md): コンポーネント、通信経路、ユーザー権限
- [docs/authorization.md](docs/authorization.md): Discord 認可、MCP ツール、許可の期限と永続化
- [docs/credential-injection.md](docs/credential-injection.md): Bearer プレースホルダー差し替えと MITM の仕組み
- [docs/deployment.md](docs/deployment.md): デプロイ、検証、更新、ロールバック
- [docs/security.md](docs/security.md): 脅威モデル、守れる境界、残る制約
- [docs/packages.md](docs/packages.md): インストールパッケージと提案
- [docs/decisions.md](docs/decisions.md): 設計判断と却下した案
