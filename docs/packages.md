# パッケージ

`ansible/roles/packages/defaults/main.yml` で、依頼されたパッケージと提案パッケージを分けています。追加で入れたいものは `hermets_extra_packages` に書きます。

## 依頼されたパッケージ

| パッケージ | 用途 |
| --- | --- |
| `tailscale` | Hermes 自身が使うホスト側 Tailscale ノード `hermets-agent`。ゲートキーパーの tsnet とは別ノード |
| `samba-client` | `smbclient` コマンドを提供する |
| `bubblewrap` | `bwrap` によるサンドボックス実行 |
| `git` | リポジトリ操作とコミット署名 |
| `openssh` | `ssh` クライアントと `sshd` |
| `gnupg` | remote-gpg-agent の `rga gpg-compat` が署名検証を委譲する本物の `gpg` |
| `sudo` | `maintainer` の Ansible 実行と管理操作 |
| `vim` | エディタ |

`smbclient` は Alpine では `samba-client` パッケージに含まれます。プレイブックの最後で `tailscale version`、`bwrap --version`、`smbclient --version`、`gpg --version` などを実行し、コマンドが入っていることを確認します。

## 提案として入れるパッケージ

| パッケージ | 理由 |
| --- | --- |
| `socat` | Unix ドメインソケットの MCP を stdio にブリッジするため。Hermes が Unix socket を直接扱えない場合に使う |
| `nftables` | `agent` UID の外向き通信制限とゲートキーパーのネットワーク制御 |
| `libcap` | `setcap` と `getcap`。ゲートキーパーバイナリに `CAP_NET_ADMIN` を限定付与する |
| `openresolv` | Tailscale の DNS 管理と resolv.conf 更新の補助 |
| `ca-certificates` | 上流 TLS 検証とゲートキーパー CA のシステム登録 |
| `curl` | プロキシ経由の動作確認と Hermes が使う HTTP クライアント |
| `jq` | Discord や Tailscale の JSON 確認、スクリプト処理 |
| `bash` | Hermes や MCP サーバーのスクリプトが bash を要求する場合の互換性 |
| `python3` | Ansible の対象側実行と Python 製 MCP サーバー |
| `py3-pip` | Python パッケージと `uv` の導入 |
| `rsync` | Ansible やメンテナンスでのファイル同期 |
| `unzip` | zip 配布物の展開 |
| `ripgrep` | Hermes の高速ファイル検索 |
| `ffmpeg` | Hermes の音声メッセージ機能 |
| `xz` | Node.js や uv が取得する `.tar.xz` の展開 |
| `build-base` | Python パッケージやネイティブ拡張のビルド |
| `linux-headers` | ネイティブ拡張のビルド |
| `libffi-dev` | `cryptography` などのビルド |
| `openssl-dev` | TLS 関連パッケージのビルド |
| `gcompat` | Hermes インストーラーが取得する Node.js バイナリの実行補助 |
| `libstdc++` | Hermes の Node.js バイナリが使う C++ ランタイム |
| `nodejs` / `npm` | Hermes の TUI とブラウザツール用。バージョンが不足する場合はインストーラーが管理 Node.js を入れる |

`uv` は `python3` と `py3-pip` を入れるのに合わせて、パッケージロールから `pip3 install uv` で導入します。`uv --version` が通ることをプレイブックで確認します。Ansible の `pip` モジュールが `packaging` を要求するため、`py3-packaging` は `common` ロールの基本パッケージで先に入れます。

## 追加候補

次のパッケージは用途に応じて `hermets_extra_packages` に追加します。

- `nodejs`: Node.js 製の MCP サーバーを npx で動かす場合
- `jq` は既定で入るが、YAML を CLI で扱うなら `yq` も便利
- SMB のマウントが必要なら `cifs-utils`
- デバッグ用に `tcpdump` や `strace` を入れる場合は、`agent` から使えない権限設定に注意する

`bubblewrap` の例は `/etc/hermets-agent/examples/bwrap-example.sh` に配置されます。`--share-net` を残さないと nftables とゲートキーパープロキシの制御から外れるので注意してください。
