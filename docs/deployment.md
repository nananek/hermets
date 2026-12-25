# デプロイと運用

## 前提

- 対象は Alpine Linux の Cloud Init イメージ（OpenRC）。`community` リポジトリを有効にできること
- 制御ノードに Go 1.27.4 以上（ビルド用）と Ansible、`community.general` コレクションがあること
- Discord bot と投稿先チャンネル、承認者にする Discord ユーザー ID を用意していること
- Hermes 用ホスト `tailscaled` の Tailscale auth key を用意していること。`hermets-gatekeeper` の tsnet は auth key なしで URL 認証できる
- remote-gpg-agent サーバでこのホスト用のクライアント証明書を発行し、CA 証明書・クライアント証明書・秘密鍵と署名鍵 fingerprint を用意していること
- `tailscale`、`samba-client`、`bubblewrap`、`git`、`openssh`、`gnupg`、`vim`、`sudo` などのパッケージを APK リポジトリから取得できること
- 対象ホストから Hermes のインストール元（`hermes-agent.nousresearch.com`、`hermes-assets.nousresearch.com`、GitHub、PyPI、nodejs.org、npm）へ到達できること。`agent` のインストールはゲートキーパーのプロキシ経由、インストーラーの取得は root で行う

## Cloud Init で maintainer を作る

`cloud-init/user-data.example.yaml` をコピーし、`ssh_authorized_keys` を実際の公開鍵に差し替えます。

```sh
cd cloud-init
cp user-data.example.yaml user-data.yaml
cp meta-data.example.yaml meta-data.yaml
# user-data.yaml の鍵を差し替える
cloud-localds seed.iso user-data.yaml meta-data.yaml
```

`maintainer` は `NOPASSWD` の sudo を持ち、パスワードログインは無効です。起動後、`maintainer` で SSH 接続できることを確認します。`user-data.example.yaml` は `sudo`、`python3`、`ca-certificates`、`openssh` を導入し、`/etc/sudoers.d/10-maintainer` を `visudo -cf` で検証します。

## バイナリを準備する

```sh
make release
make release-rga
```

制御ノードの `dist/` に Linux 用の `amd64` と `arm64` バイナリができます。`make release` は `hermets-gatekeeper`、`make release-rga` は remote-gpg-agent のクライアント `rga` をビルドします。`make release-rga` は Docker の `golang:1.27.4` を使い、upstream の固定コミットを取得します。手元のチェックアウトを使う場合は `RGA_SOURCE_DIR=/path/to/remote-gpg-agent make release-rga` を指定します。Go が手元にない場合は Docker を使います。

```sh
make docker-release DOCKER_ARGS="--net=host"
```

`DOCKER_ARGS` は環境のパッケージプロキシや認証に合わせて指定します。リポジトリの Makefile や Dockerfile には環境固有のプロキシ設定を書きません。

## Ansible の設定

```sh
cd ansible
cp inventory/hosts.yml.example inventory/hosts.yml
cp group_vars/all/vault.yml.example group_vars/all/vault.yml
ansible-galaxy collection install -r requirements.yml
# vault.yml を編集して ansible-vault encrypt する
ansible-vault encrypt group_vars/all/vault.yml
```

`group_vars/all/vars.yml` には UID、GID、パッケージ、Tailscale のホスト名、nftables の CIDR など秘密でない値を置きます。`vault.yml` には次を置きます。

| 変数 | 内容 |
| --- | --- |
| `hermets_discord_bot_token` | Discord bot のトークン |
| `hermets_discord_channel_id` | 承認メッセージを投稿するチャンネル ID |
| `hermets_discord_allowed_user_ids` | 承認できる Discord ユーザー ID の配列 |
| `hermets_gatekeeper_tailscale_authkey` | 任意。空なら tsnet ノードをログイン URL で認証する。無人構築する場合だけ設定する |
| `hermets_agent_tailscale_authkey` | 任意。ホスト `tailscaled` 用 auth key。空なら自動接続をスキップ |
| `hermets_rga_url` / `hermets_rga_ca_cert` / `hermets_rga_client_cert` / `hermets_rga_client_key` | remote-gpg-agent の mTLS 接続情報（`hermets_rga_enabled` が true のとき必須） |
| `hermets_rga_default_key_fingerprint` | remote-gpg-agent の署名鍵 fingerprint（git 署名を有効にするとき必須） |
| `hermets_rga_server_fingerprint_sha256` / `hermets_rga_timeout_sec` | 任意。サーバ証明書の pin と承認待ちタイムアウト |
| `hermets_persistent_allow_domains` | 恒常的に許可するドメイン |
| `hermets_credentials` | 認証情報を差し替えるホストと秘密の一覧 |
| `hermets_mcp_servers` | Hermes に設定する MCP サーバーのマップ |
| `hermets_maintainer_authorized_keys` / `hermets_agent_authorized_keys` | 必要なら SSH 公開鍵を追加 |

`hermets_discord_endpoint` は `vars.yml` で設定します。空なら公式 Discord を使います。セルフホストの Discord 互換サーバー（Spacebar など）を使う場合は、そのベース URL（例: `https://spacebar.example.com`）を設定してください。REST API のバージョンは `hermets_discord_api_version` で指定します（既定 `"9"`、v10 なら `"10"`）。REST API の `/api/v<version>/` と Gateway、Message Components の Interaction を互換実装している必要があります。

`hermets_rga_enabled`、`hermets_rga_git_signing_enabled`、`hermets_mcp_enabled` は `vars.yml` で無効にできます。MCP サーバーに `credential` を書くと、ゲートキーパーの恒常許可とヘッダー差し替えルートも自動で登録されます。詳しい書式は [remote-gpg-agent.md](remote-gpg-agent.md) と [mcp.md](mcp.md) にあります。

`hermets_agent_tailscale_authkey` と `hermets_gatekeeper_tailscale_authkey` はどちらも空にできます。gatekeeper は初回起動時に tsnet のログイン URL が出力され、agent は自動接続をスキップするので、必要に応じてホストで `tailscale up` を実行してください。2 つのノードは別名（既定 `hermets-gatekeeper` と `hermets-agent`）で登録されます。

## 実行

```sh
ansible-playbook -i inventory/hosts.yml site.yml --ask-vault-pass
```

実行後、ゲートキーパーの tsnet を URL 認証にする場合は、ログイン URL を確認してブラウザで開きます。

```sh
sudo jq -r '.state, .auth_url' /var/lib/hermets-gatekeeper/tailscale-status.json
# または
sudo hermets-gatekeeper ts-status --config /etc/hermets-gatekeeper/config.yaml
```

認証が終わると `state` が `Running` になり、`auth_url` は空になります。ログイン URL はサービスログ `/var/log/hermets-gatekeeper/current.log` にも出ます。ログイン URL はノードを認証できる値なので、必要な人だけが読める場所で扱ってください。tailnet の MagicDNS と HTTPS を有効にしていれば、認証後は `https://hermets-gatekeeper/` で Web コンソールを開けます。`http://hermets-gatekeeper/` は HTTPS にリダイレクトされ、従来の `http://hermets-gatekeeper:8080/` も使えます。

Hermes は公式インストーラーで `agent` の `~/.hermes/hermes-agent` に導入され、`~/.local/bin/hermes` から起動できます。プレイブックは `.hermes-bootstrap-complete` がある場合は再インストールをスキップし、更新は `agent` の `hermes update` に任せます。初回の導入と設定が終わったあと、プレイブックは `~/.hermes` 配下を変更しません。Webapp や MCP の設定は `agent` 側で自由に変更でき、再実行で上書きされません。Hermes gateway は OpenRC の `hermes-gateway` サービスとして `agent` ユーザーで自動起動します (`hermes gateway run --external-supervisor`、`/etc/hermets-agent/env` を読み込み)。停止・無効化する場合は `hermets_hermes_gateway_service_enabled: false` を使います。Hermes Webapp は初回に既定で有効化し、`127.0.0.1:9120` で待ち受ける設定を入れます (`hermets_hermes_webapp_enabled: true`、`hermets_hermes_webapp_host: 127.0.0.1`、`hermets_hermes_webapp_port: 9120`)。リバースプロキシや Tailscale Serve 経由で `https://hermes.<tailnet>.ts.net` のような Host でアクセスする場合は、初回設定として `hermets_hermes_webapp_public_url` に同じ HTTPS URL を設定するか、導入後に `agent` で `hermes config set webapp.public_url <URL>` を実行してください。未設定のまま非ループバック Host でアクセスすると `Invalid Host header` になります。

```sh
sudo -u agent -H sh -lc 'hermes --version'
sudo -u agent -H sh -lc 'hermes update'
```

インストールと更新はゲートキーパーのプロキシを通るため、`hermets_hermes_update_allow_domains` のドメインが恒常許可に含まれます。`hermets_hermes_skip_browser: true` が既定で、Chromium は導入しません。ブラウザツールも使う場合は `false` にして Playwright の配布ドメインを許可してください。

`agent` には remote-gpg-agent のクライアント `rga`、クライアント証明書、`~/.local/bin/rga-gpg-sign`、git 署名設定が入ります。`hermets_mcp_servers` を設定している場合は、初回に Hermes の `~/.hermes/config.yaml` の `mcp_servers` が書き込まれます。2 回目以降は Hermes 側の設定を変更しません。MCP に `credential` を付けた HTTP サーバーは、ゲートキーパーのドメイン許可とシークレット差し替えも同時に設定されます。詳しい確認方法は [remote-gpg-agent.md](remote-gpg-agent.md) と [mcp.md](mcp.md) を参照してください。

対象ホストでサービスとルールを確認します。

```sh
sudo rc-service hermets-gatekeeper status
sudo rc-service hermes-gateway status
sudo hermets-gatekeeper check-config --config /etc/hermets-gatekeeper/config.yaml
sudo hermets-gatekeeper ts-status --config /etc/hermets-gatekeeper/config.yaml
tailscale status
sudo nft list table inet hermets
sudo -u agent -H sh -lc 'hermes --version'
sudo -u agent -H sh -lc 'rga ping'
sudo -u agent -H sh -lc 'hermes mcp list --json'
sudo -u agent -H sh -lc 'git config --global --get commit.gpgsign'
```

`agent` から直接の HTTPS が遮断されることを確認します。

```sh
sudo su -s /bin/sh agent -c 'curl --noproxy "" --max-time 5 https://example.com/'
# 失敗することを確認する
```

プロキシ経由で、恒常許可ドメインへ到達できることを確認します。許可のないドメインは `403` になります。

`agent` から `hermets-gatekeeper` MCP のツール一覧を確認する場合は、`socat` で stdio にブリッジして MCP クライアントから呼ぶか、Hermes の MCP 設定に `socat UNIX-CONNECT:/run/hermets-gatekeeper/mcp.sock STDIO` を入れます。

```sh
sudo su -s /bin/sh agent -c \
  'printf "%s\n" "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/list\"}" | socat - UNIX-CONNECT:/run/hermets-gatekeeper/mcp.sock'
```

## 許可の追加と変更

恒常許可ドメインや認証情報ルートを変えるときは `vault.yml` を編集してプレイブックを再実行します。Hermes の更新用ドメインは `group_vars/all/vars.yml` の `hermets_hermes_update_allow_domains` で管理します。`config.yaml` と秘密ファイルが更新され、ハンドラで `hermets-gatekeeper` が再起動します。変更後は `grants.json` に残っている期限内許可も必要に応じて `revoke_network_access` で消してください。

秘密トークンをローテーションするときは `hermets_credentials` の `secret` を更新して再実行します。古い秘密ファイルは `vault.yml` から項目を消しても自動削除されないため、不要なら `/etc/hermets-gatekeeper/secrets/` から手動で削除して再起動します。

## ロールバックと停止

サービスを止めても nftables のルールは残します。ゲートキーパーが停止した状態で `agent` のインターネット接続が開くのを避けるためです。完全に元へ戻すときは管理者がルールを削除します。

```sh
rc-service hermets-gatekeeper stop
nft delete table inet hermets
```

CA を作り直す場合は、`/etc/init.d/hermets-gatekeeper` を止め、`/etc/hermets-gatekeeper/ca.crt` と `ca.key` を退避してからプレイブックを再実行します。CA が変わると、Hermes 側の信頼ストアも更新されます。

## デバッグ

- サービスログ: `/var/log/hermets-gatekeeper/current.log`
- 設定検証: `sudo hermets-gatekeeper check-config --config /etc/hermets-gatekeeper/config.yaml`
- tsnet 状態: `sudo hermets-gatekeeper ts-status --config /etc/hermets-gatekeeper/config.yaml`、`/var/lib/hermets-gatekeeper/tailscale-status.json`
- nftables ルールの確認: `sudo nft list table inet hermets`
- 生成されるルールの確認: `sudo hermets-gatekeeper print-firewall --config /etc/hermets-gatekeeper/config.yaml`
- 権限確認: `getcap /opt/hermets-gatekeeper/bin/hermets-gatekeeper`、`ls -l /run/hermets-gatekeeper/mcp.sock`、`ls -l /etc/hermets-gatekeeper/secrets`、`sudo -u agent -H ls -ld ~/.config/remote-gpg-agent`
- Hermes の状態: `sudo -u agent -H sh -lc 'command -v hermes && hermes --version'`、`~/.hermes/logs/`
- remote-gpg-agent: `sudo -u agent -H sh -lc 'rga ping'`、`sudo -u agent -H sh -lc 'rga keys'`、`sudo -u agent -H sh -lc 'git config --global --list'`
- MCP: `sudo -u agent -H sh -lc 'hermes mcp list --json'`、`sudo -u agent -H sh -lc 'hermes mcp test <name>'`
- Web コンソール: `https://hermets-gatekeeper/`、JSON は `/api/status`（HTTP `:80` は HTTPS へリダイレクト、`http://hermets-gatekeeper:8080/` も互換用）

ログレベルは `hermets_gatekeeper_log_level`（既定 `info`）で変更できます。`debug` にすると接続先や承認処理の詳細が出ますが、秘密トークンの値は出ません。tsnet のログイン URL は `info` でもログへ出ます。
