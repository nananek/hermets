# セキュリティモデル

## 守りたいもの

- `agent` 上で動く Hermes から、無制限のインターネット接続をさせない
- Hermes に LLM API キーや恒常 MCP の Bearer トークンを見せない
- 外向き通信の許可を、人間が Discord 上で確認してから与える
- ゲートキーパーが停止したときに通信が開いたままにならない

## 信頼する主体

`maintainer`、`root`、Discord の承認ユーザー、Ansible Vault の鍵を管理する人は信頼します。`agent` と、その上で動く Hermes および Hermes が実行するコードは信頼しません。`gatekeeper` はネットワーク制御と秘密トークンの保持を担当するため、侵害されるとトークンが漏れる前提で考えます。

## 権限分離

`agent` は非特権ユーザーで、sudo もファイルケーパビリティも持ちません。次のものにアクセスできません。

- `/etc/hermets-gatekeeper/config.yaml`（`0640 root:gatekeeper`、親ディレクトリ `0750 root:gatekeeper`）
- `/etc/hermets-gatekeeper/secrets/*.token`（`0600 gatekeeper:gatekeeper`、ディレクトリ `0700`）
- `/etc/hermets-gatekeeper/ca.key`（`0600 gatekeeper:gatekeeper`）
- `/var/lib/hermets-gatekeeper/tailscale-status.json`（`0600 gatekeeper:gatekeeper`。未認証時の tsnet ログイン URL を含む）
- `/opt/hermets-gatekeeper/bin/hermets-gatekeeper`（`0750 root:gatekeeper`、親ディレクトリ `0750 root:gatekeeper`）

バイナリに付けた `cap_net_admin+ep` は `gatekeeper` グループのユーザーだけが実行できるため、`agent` が実行してケーパビリティを得ることはできません。`gatekeeper` はログインシェルを持たず、対話ログインできません。

`agent` は補助グループ `hermets` に所属し、`/run/hermets-gatekeeper/mcp.sock`（`0660 gatekeeper:hermets`）へ接続できます。MCP サーバーは `SO_PEERCRED` で接続元 UID を確認し、`server.allowed_uids` に含まれない接続を拒否します。

## ネットワーク制御

nftables は `agent` の UID が発するパケットだけを対象に、ループバック、Tailscale の CGNAT 範囲、許可 DNS サーバーの 53 番ポート以外を破棄します。ルールは OpenRC の `start_pre` が root で適用し、`hermets-gatekeeper` 起動時にも再適用します。サービス停止時にルールを消さないので、ゲートキーパーが落ちても `agent` の直接インターネット接続は開きません。

プロキシはループバックの `127.0.0.1:18080` だけで待ち受けます。設定検証で、ループバック以外を待ち受けようとすると起動を拒否します。接続先ポートは既定で 80 と 443 に限定し、ホストは恒常許可リストまたは有効な期限付き許可に一致する必要があります。

## 認証情報の保護

恒常 MCP の実トークンは `gatekeeper` 所有の `0600` ファイルに置き、プロセス起動時に読み込みます。Hermes は `Authorization: Bearer HERMETS_REPLACE_THIS` だけを送り、プロキシが上流へのリクエスト時に実トークンへ書き換えます。プロキシは Authorization の値をログへ出しません。プレースホルダーが残ったリクエストは上流へ転送せず `502` にします。

MITM は `credentials` に登録したホストだけで行い、それ以外の許可ホストは TLS を検査せずトンネルします。CA 秘密鍵は `0600` で `gatekeeper` だけが読めます。CA 証明書はシステムの信頼ストアへ追加するため、CA 秘密鍵が漏れると `agent` を含むホスト上のクライアントが偽サーバーを信頼します。CA 鍵の保護はゲートキーパーの保護と同じ重要度になります。

上流の TLS 証明書検証は無効化しません。TLS バージョンは 1.2 以上に限定します。

## 残る制約

- 許可した DNS サーバーへの UDP/TCP 53 は通します。DNS トンネリングによる少量のデータ持ち出しは防ぎません。DNS も厳密に制御したい場合は、ゲートキーパーに DNS プロキシを追加し、許可ドメイン以外の名前解決を拒否する拡張が必要です。
- Tailscale の CGNAT 範囲への通信は全ポート許可しています。tailnet 内のノードは信頼できる前提です。侵害された tailnet ノードへ `agent` が直接接続できることになります。`hermets-agent` は `--accept-routes=false` で接続するため、tailnet の subnet router や exit node 経由でインターネットへ抜ける経路は既定で張られません。`hermets_agent_tailscale_accept_routes` を `true` にすると、tailnet 側のルート次第でゲートキーパーを迂回できるため注意してください。
- HTTP 以外のプロトコルでインターネットへ出ることはできません。`git` の SSH、`smbclient`、`ssh` などは tailnet 内またはローカルに限られます。インターネット上の SMB や SSH を使いたい場合は、要件に応じて専用のプロキシや許可ルールを追加してください。
- Hermes や MCP クライアントが `HTTPS_PROXY` を解釈しない場合、そのクライアントはインターネットへ出られません。これは安全側の失敗です。プロキシを解釈できるクライアントを使うか、クライアント側でプロキシを明示設定してください。
- `NO_PROXY` に含めた `.ts.net` 宛ての HTTP はプロキシを通りません。tailnet 上の MCP でトークン差し替えを使う場合は、そのホストを `NO_PROXY` から外し、恒常許可と `credentials` に登録してください。
- 保留中の承認リクエストはメモリだけにあります。再起動で消え、Hermes 側にはタイムアウトまたは接続断として見えます。
- Discord チャンネルは承認メッセージを閲覧できる範囲を絞ってください。ボタンを押せるのは `allowed_user_ids` のユーザーだけですが、メッセージ自体にはドメインと理由が表示されます。
- ゲートキーパーの tsnet を URL 認証にした場合、ログイン URL は状態ファイルとサービスログに出ます。どちらも `agent` から読めない権限ですが、URL を入手した人はノードを認証できます。`get_tailscale_status` MCP はログイン URL を返しません。認証完了後は URL が状態ファイルから消えます。
- `gatekeeper` プロセスや `root` が侵害された場合、秘密トークンとネットワーク制御は奪われます。`maintainer` の SSH 鍵と Ansible Vault のパスワードも同様に重要な秘密です。
- `bubblewrap` の例は `--share-net` を使い、nftables とプロキシの制御を維持します。`--unshare-net` にするとネットワーク名前空間が分離され、プロキシにも接続できなくなります。
- ループバックへの通信は許可しているため、同じホストで待ち受ける別サービスがあれば `agent` から接続できます。ループバックに秘密を扱うサービスを置く場合は、別の認証を付けてください。
- Hermes の自律更新用に、`hermets_hermes_update_allow_domains` のドメイン（GitHub、PyPI、Node.js、npm など）を恒常許可しています。この一覧はアプリケーションの供給網であり、侵害されると `agent` が悪意ある更新を取得する可能性があります。不要なドメインは削除し、可能ならコミットやバージョンを固定してください。
- `hermets_mcp_servers` の HTTP サーバーに `credential` を付けると、URL ホストが恒常許可ドメインに自動追加されます。Vault に登録した MCP サーバーだけを許可する前提で、不要なサーバー定義は削除してください。実トークンはゲートキーパーの `0600` シークレットファイルにあり、Hermes の `~/.hermes/config.yaml` にはプレースホルダーだけを書きます。
- remote-gpg-agent のクライアント秘密鍵は `~/.config/remote-gpg-agent/client.key` に `agent` 所有の `0600` で置き、ディレクトリは `0700` にします。秘密鍵と Vault の `hermets_rga_client_key` は同じ機密として扱ってください。クライアント証明書を失効させるには remote-gpg-agent サーバ側の `RGA_REVOKED_CLIENT_FPS` を更新する必要があります。
- remote-gpg-agent の `rga` は tailnet 上のサーバへ直接接続します。tailnet 宛て通信は nftables で許可されているため、サーバまたは tailnet ノードが侵害されると `agent` の署名要求が影響を受けます。ただし返却された署名は `rga` がピン留めした fingerprint と送信データで検証します。
- Web コンソールは tailnet 内向けの HTTPS `:443` と互換用 HTTP `:8080` で誰にでも状態を見せ、有効な許可を取り消せます。HTTP `:80` は HTTPS へリダイレクトします。新しい許可の作成や承認はできません。コンソールの内容を限定したい場合は tailnet の ACL を使ってください。

## デプロイ時の確認項目

- `agent` から `/etc/hermets-gatekeeper/secrets/` と `/opt/hermets-gatekeeper/bin/` が読めないこと
- `maintainer` の SSH が鍵ログインだけで、パスワードがロックされていること
- `rc-service hermets-gatekeeper status` が running であること
- `nft list table inet hermets` に `agent` UID の drop ルールがあること
- `tailscale status` で `hermets-agent` と `hermets-gatekeeper` が別ノードとして見えること
- `hermets-gatekeeper print-firewall` と `nft list table inet hermets` の内容が一致すること
- Discord の承認ユーザー ID が正しいこと
