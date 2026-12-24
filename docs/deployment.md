# デプロイと運用

## 前提

- 対象は Alpine Linux の Cloud Init イメージ（OpenRC）。`community` リポジトリを有効にできること
- 制御ノードに Go 1.26.3 以上（ビルド用）と Ansible、`community.general` コレクションがあること
- Discord bot と投稿先チャンネル、承認者にする Discord ユーザー ID を用意していること
- Tailscale の auth key を2つ用意していること（`hermets-gatekeeper` の tsnet 用と `hermets-agent` のホスト用）
- `tailscale`、`samba-client`、`bubblewrap`、`git`、`openssh`、`vim`、`sudo` などのパッケージを APK リポジトリから取得できること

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
| `hermets_gatekeeper_tailscale_authkey` | tsnet ノード用 auth key |
| `hermets_agent_tailscale_authkey` | ホスト `tailscaled` 用 auth key |
| `hermets_persistent_allow_domains` | 恒常的に許可するドメイン |
| `hermets_credentials` | 認証情報を差し替えるホストと秘密の一覧 |
| `hermets_maintainer_authorized_keys` / `hermets_agent_authorized_keys` | 必要なら SSH 公開鍵を追加 |

`hermets_gatekeeper_tailscale_enabled: true` のあいだは、ゲートキーパー用 auth key が必須です。`hermets_agent_tailscale_authkey` も常に必須です。2 つのノードは別名（既定 `hermets-gatekeeper` と `hermets-agent`）で登録されます。

## 実行

```sh
ansible-playbook -i inventory/hosts.yml site.yml --ask-vault-pass
```

実行後、対象ホストでサービスとルールを確認します。

```sh
rc-service hermets-gatekeeper status
hermets-gatekeeper check-config --config /etc/hermets-gatekeeper/config.yaml
tailscale status
nft list table inet hermets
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

恒常許可ドメインや認証情報ルートを変えるときは `vault.yml` を編集してプレイブックを再実行します。`config.yaml` と秘密ファイルが更新され、ハンドラで `hermets-gatekeeper` が再起動します。変更後は `grants.json` に残っている期限内許可も必要に応じて `revoke_network_access` で消してください。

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
- 設定検証: `hermets-gatekeeper check-config --config /etc/hermets-gatekeeper/config.yaml`
- nftables ルールの確認: `nft list table inet hermets`
- 生成されるルールの確認: `hermets-gatekeeper print-firewall --config /etc/hermets-gatekeeper/config.yaml`
- 権限確認: `getcap /opt/hermets-gatekeeper/bin/hermets-gatekeeper`、`ls -l /run/hermets-gatekeeper/mcp.sock`、`ls -l /etc/hermets-gatekeeper/secrets`

ログレベルは `hermets_gatekeeper_log_level`（既定 `info`）で変更できます。`debug` にすると接続先や承認処理の詳細が出ますが、秘密トークンの値は出ません。
