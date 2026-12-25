# remote-gpg-agent

`agent` ユーザーの git コミット署名を [nananek/remote-gpg-agent](https://github.com/nananek/remote-gpg-agent) に委ねるためのクライアント設定です。署名サーバ、PWA、パスキー、OpenPGP 鍵は upstream の手順で別ホストに用意し、このリポジトリでは Alpine ホスト側のクライアントだけを設定します。

## ビルド

`nananek/remote-gpg-agent` のクライアント `rga` は Go 1.27 系を要求するため、Docker の `golang:1.27.4` でビルドします。

```sh
make release-rga
```

`dist/rga-linux-amd64` と `dist/rga-linux-arm64` ができます。既定では upstream の固定コミットを GitHub から取得します。手元のチェックアウトを使う場合は `RGA_SOURCE_DIR=/path/to/remote-gpg-agent make release-rga` を実行します。

## Vault 変数

`ansible/group_vars/all/vault.yml` に次の値を置きます。

| 変数 | 内容 |
| --- | --- |
| `hermets_rga_url` | `https://rga.<tailnet>.ts.net:8443` 形式の mTLS エンドポイント |
| `hermets_rga_ca_cert` | remote-gpg-agent の CA 証明書 PEM |
| `hermets_rga_client_cert` | このホスト向けクライアント証明書 PEM |
| `hermets_rga_client_key` | クライアント秘密鍵 PEM |
| `hermets_rga_server_fingerprint_sha256` | 任意。サーバ証明書の SHA-256 fingerprint を 40 桁 hex で固定する |
| `hermets_rga_default_key_fingerprint` | PWA で作った OpenPGP 鍵の 40 桁 fingerprint |
| `hermets_rga_timeout_sec` | 任意。PWA 承認待ちの上限秒数。既定 900 |

`hermets_rga_enabled: false` でクライアント設定を止められます。fingerprint をまだ用意していない場合は `hermets_rga_git_signing_enabled: false` にすると、証明書とクライアント設定だけを先に配置できます。両方とも `ansible/group_vars/all/vars.yml` の既定値は `true` です。

## 配置されるファイル

- `/usr/local/bin/rga`: クライアントバイナリ。`root:root`、`0755`
- `~/.config/remote-gpg-agent/config.json`: クライアント設定。`0600`
- `~/.config/remote-gpg-agent/ca.pem`、`client.pem`、`client.key`: 証明書と秘密鍵。すべて `0600`
- `~/.local/bin/rga-gpg-sign`: git の `gpg.program` 用ラッパー。`0755`
- `~/.gitconfig`: `gpg.program`、`gpg.format=openpgp`、`user.signingkey`、`commit.gpgsign=true` を設定

ディレクトリ `~/.config/remote-gpg-agent/` は `0700` で作成します。クライアント秘密鍵は Vault から配置され、`agent` 以外は読みません。

## 動作確認

```sh
sudo -u agent -H sh -lc 'rga ping'
sudo -u agent -H sh -lc 'rga keys'
sudo -u agent -H sh -lc 'git config --global --get gpg.program'
sudo -u agent -H sh -lc 'git config --global --get commit.gpgsign'
```

`rga ping` が `{"mode":"client","ok":true}` を返せば、Tailscale 経由の mTLS 接続とクライアント証明書が通っています。`agent` の `NO_PROXY` には `.ts.net` が含まれるため、`rga.<tailnet>.ts.net` 宛ての通信はゲートキーパープロキシを通らず tailnet に直接接続します。nftables は `agent` の tailnet 宛て通信を許可しています。

署名するリポジトリで、通常の `git commit` が PWA の承認待ちになり、承認後に `git log --show-signature` が通ることを確認します。

## 証明書の更新と失効

クライアント証明書を更新するときは、remote-gpg-agent のサーバで端末用の証明書を発行し直し、Vault の `hermets_rga_client_cert` と `hermets_rga_client_key` を差し替えてプレイブックを再実行します。

古いクライアント証明書は自動では失効しません。失効させる場合は upstream の `RGA_REVOKED_CLIENT_FPS` にサーバ側で fingerprint を追加し、サーバを再起動します。OpenPGP 鍵自体のローテーションは PWA とサーバ側の運用で行います。
