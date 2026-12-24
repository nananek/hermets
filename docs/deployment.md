# デプロイと運用

## 前提

- 対象は Alpine Linux の Cloud Init イメージ（OpenRC）。`community` リポジトリを有効にできること
- 制御ノードに Go 1.26.3 以上（ビルド用）と Ansible、`community.general` コレクションがあること
- Discord bot と投稿先チャンネル、承認者にする Discord ユーザー ID を用意していること
- Hermes 用ホスト `tailscaled` の Tailscale auth key を用意していること。`hermets-gatekeeper` の tsnet は auth key なしで URL 認証できる
- `tailscale`、`samba-client`、`bubblewrap`、`git`、`openssh`、`vim`、`sudo` などのパッケージを APK リポジトリから取得できること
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
```

制御ノードの `dist/` に Linux 用の `amd64` と `arm64` バイナリができます。Ansible は `/etc/hermets-gatekeeper/config.yaml` と併せてこのバイナリを配布します。Go が手元にない場合は Docker を使います。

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
| `hermets_agent_tailscale_authkey` | ホスト `tailscaled` 用 auth key（必須） |
| `hermets_persistent_allow_domains` | 恒常的に許可するドメイン |
| `hermets_credentials` | 認証情報を差し替えるホストと秘密の一覧 |
| `hermets_maintainer_authorized_keys` / `hermets_agent_authorized_keys` | 必要なら SSH 公開鍵を追加 |

`hermets_agent_tailscale_authkey` は必須です。`hermets_gatekeeper_tailscale_authkey` は空にでき、その場合は初回起動時に tsnet のログイン URL が出力されます。2 つのノードは別名（既定 `hermets-gatekeeper` と `hermets-agent`）で登録されます。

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

認証が終わると `state` が `Running` になり、`auth_url` は空になります。ログイン URL はサービスログ `/var/log/hermets-gatekeeper/current.log` にも出ます。ログイン URL はノードを認証できる値なので、必要な人だけが読める場所で扱ってください。認証後は `http://hermets-gatekeeper:8080/` で Web コンソールを開けます。

Hermes は公式インストーラーで `agent` の `~/.hermes/hermes-agent` に導入され、`~/.local/bin/hermes` から起動できます。プレイブックは `.hermes-bootstrap-complete` がある場合は再インストールをスキップし、更新は `agent` の `hermes update` に任せます。

```sh
sudo -u agent -H sh -lc 'hermes --version'
sudo -u agent -H sh -lc 'hermes update'
```

インストールと更新はゲートキーパーのプロキシを通るため、`hermets_hermes_update_allow_domains` のドメインが恒常許可に含まれます。`hermets_hermes_skip_browser: true` が既定で、Chromium は導入しません。ブラウザツールも使う場合は `false` にして Playwright の配布ドメインを許可してください。

対象ホストでサービスとルールを確認します。

```sh
sudo rc-service hermets-gatekeeper status
sudo hermets-gatekeeper check-config --config /etc/hermets-gatekeeper/config.yaml
sudo hermets-gatekeeper ts-status --config /etc/hermets-gatekeeper/config.yaml
tailscale status
sudo nft list table inet hermets
sudo -u agent -H sh -lc 'hermes --version'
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
- 権限確認: `getcap /opt/hermets-gatekeeper/bin/hermets-gatekeeper`、`ls -l /run/hermets-gatekeeper/mcp.sock`、`ls -l /etc/hermets-gatekeeper/secrets`
- Hermes の状態: `sudo -u agent -H sh -lc 'command -v hermes && hermes --version'`、`~/.hermes/logs/`
- Web コンソール: `http://hermets-gatekeeper:8080/`、JSON は `/api/status`

ログレベルは `hermets_gatekeeper_log_level`（既定 `info`）で変更できます。`debug` にすると接続先や承認処理の詳細が出ますが、秘密トークンの値は出ません。tsnet のログイン URL は `info` でもログへ出ます。
