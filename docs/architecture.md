# アーキテクチャ

## ユーザーと権限

| ユーザー | 用途 | 権限 |
| --- | --- | --- |
| `maintainer` | Ansible の SSH ログインと実行 | `wheel` 所属、`/etc/sudoers.d/20-maintainer` で `NOPASSWD:ALL` |
| `agent` | Hermes の実行（非特権） | UID/GID 2001、補助グループ `hermets`、sudo なし |
| `gatekeeper` | `hermets-gatekeeper` デーモン | UID/GID 2002、ログインシェル `/sbin/nologin`、補助グループ `hermets` |
| `root` | OS と `tailscaled` | `/etc/init.d/hermets-gatekeeper` の `start_pre` で nftables を適用 |

`hermets` グループは Unix socket の所有グループです。`agent` と `gatekeeper` だけが所属し、socket は `0660` で作られます。`gatekeeper` の状態ディレクトリ、秘密ファイル、設定ディレクトリは `agent` から読めない権限にします。

`hermets-gatekeeper` バイナリは `root:gatekeeper` の `0750` で、ディレクトリ `/opt/hermets-gatekeeper` も `0750 root:gatekeeper` です。`agent` はグループに入っていないため実行できません。ファイルケーパビリティ `cap_net_admin+ep` は `gatekeeper` が起動したときだけ有効になります。

## プロセス構成

```text
┌──────────────────────── agent (UID 2001) ─────────────────────────┐
│ Hermes                                                            │
│  ├─ HTTPS_PROXY=http://127.0.0.1:18080                           │
│  ├─ UNIX /run/hermets-gatekeeper/mcp.sock                        │
│  └─ tailscaled 経由の tailnet 通信 (ホストノード hermets-agent)    │
└───────────────────────────────────────────────────────────────────┘
                 │ loopback TCP / Unix socket
┌─────────────────▼──────────── gatekeeper (UID 2002) ──────────────┐
│ hermets-gatekeeper                                               │
│  ├─ MCP server (Unix socket, SO_PEERCRED で UID を確認)            │
│  ├─ HTTP(S) proxy (127.0.0.1:18080, 許可確認, MITM, Bearer 差替え) │
│  ├─ Discord bot (承認メッセージとボタン操作)                        │
│  ├─ tsnet node (ホストの tailscaled とは別ノード hermets-gatekeeper) │
│  └─ nftables 適用 (CAP_NET_ADMIN)                                 │
└───────────────────────────────────────────────────────────────────┘
```

## 外向き通信の制御

`hermets-gatekeeper` は専用テーブル `inet hermets` の `output` フックに、`agent` の UID だけを対象にしたルールを作ります。

- ループバック (`127.0.0.0/8`, `::1/128`) への通信を許可する
- Tailscale の CGNAT 範囲 (`100.64.0.0/10`, `fd7a:115c:a1e0::/48`) への通信を許可する
- 設定した DNS サーバーの UDP/TCP 53 を許可する
- それ以外の `agent` 発の通信をカウンタ付きで破棄する

`gatekeeper`、`maintainer`、`root` の通信はこのルールの対象外です。`tailscaled` は root で動くため、その制御通信や暗号化トンネルは制限されません。Hermes が tailnet 内のノードへ直接接続する経路は許可されます。

インターネット向けの HTTP/HTTPS は、`agent` の環境変数 `HTTP_PROXY` / `HTTPS_PROXY` で `127.0.0.1:18080` に向けます。プロキシは接続先ホストとポートを確認し、許可されたドメインだけを通します。`agent` の直接通信は nftables で落ちるので、プロキシを無視するクライアントはインターネットへ出られません。

OpenRC の `start_pre` が root で同じルールファイルを適用し、デーモン起動後にも `hermets-gatekeeper` が自分のケーパビリティで再適用します。サービスを停止してもルールは残すので、ゲートキーパーが落ちた状態で `agent` の通信が開くことはありません。ルールを外す場合は管理者が `nft delete table inet hermets` を実行します。

## MCP サーバー

Unix ドメインソケットは改行区切りの JSON-RPC 2.0（MCP の stdio トランスポートと同じフレーミング）を受け付けます。接続時に `SO_PEERCRED` で相手の UID を確認し、`server.allowed_uids` に含まれない接続を閉じます。

提供するツールは次の5つです。

- `request_network_access`: ドメイン、理由、任意の TTL を Discord 承認へ回し、`approved` / `denied` / `question` の結果を返す。恒久許可にするかは承認者が Discord で決める。質問の場合は `question` を読んで再申請する
- `list_network_access`: 現在有効な許可と恒常許可リストを返す
- `revoke_network_access`: 許可 ID を指定して取り消す
- `list_credential_routes`: 認証情報差し替え対象のホストとプレースホルダーを返す（秘密は返さない）
- `get_tailscale_status`: 埋め込み tsnet ノードの状態、ホスト名、Tailscale IP を返す。ログイン URL は返さない

Hermes が Unix socket を直接扱えない場合は、`socat UNIX-CONNECT:/run/hermets-gatekeeper/mcp.sock STDIO` を MCP コマンドとして設定します。設定例は `/etc/hermets-agent/examples/mcp-servers.example.yaml` にあります。

## 認証情報差し替えプロキシ

プロキシは通常の HTTP フォワードプロキシと `CONNECT` を受け付けます。接続先が `credentials` に登録したホストに一致する場合だけ TLS を終端して HTTP を検査し、`Authorization: Bearer HERMETS_REPLACE_THIS` を設定済みの秘密トークンへ書き換えます。登録のないホストは TLS を検査せずトンネルするだけで、クライアントの証明書検証を変更しません。

詳細は [credential-injection.md](credential-injection.md) を参照してください。

## Tailscale ノード

Tailscale は2つの独立したノードとして動きます。

- `hermets-agent`: ホストの `tailscaled` が担当する Hermes 用ノード。`hermets_agent_tailscale_authkey` が設定されていれば自動で接続する (空ならスキップ)
- `hermets-gatekeeper`: `hermets-gatekeeper` に埋め込んだ `tsnet.Server` が担当するノード。状態を `/var/lib/hermets-gatekeeper/tsnet` に保存する

`hermets-gatekeeper` ノードは auth key が設定されていればそれで接続します。auth key ファイルがない場合は URL 認証へ切り替わります。`tsnet` の `BrowseToURL` を監視し、ログイン URL をサービスログと `/var/lib/hermets-gatekeeper/tailscale-status.json`（`0600`）へ書き、認証後の状態と Tailscale IP も同じファイルへ更新します。ログイン URL は `agent` 向け MCP には返しません。

状態は root または `gatekeeper` として `hermets-gatekeeper ts-status --config /etc/hermets-gatekeeper/config.yaml` を実行して確認できます。`tsnet` ノードは認証後に tailnet 内向けの HTTPS `:443`（MagicDNS/HTTPS 有効時）と HTTP `:8080` で `/healthz`、`/status`、Web コンソールを公開します。HTTP `:80` は同じホストの HTTPS URL へ 301 リダイレクトします。`/status` はバージョン、有効な許可の数、保留中の承認数、tsnet の公開状態を返します。`tailscale.proxy_egress: true` にすると、プロキシの上流接続を `tsnet` ノードの `Dial` 経由にします。既定はホストの通常ネットワークです。

## Web コンソール

HTTPS `:443` と互換用の HTTP `:8080` リスナーの `/` で、ビルドを埋め込んだ単一 HTML の Web コンソールを配信します。HTTP `:80` は HTTPS へリダイレクトするだけです。外部 CSS や JavaScript は読み込みません。表示するのはバージョン、tsnet の状態、承認待ち、有効な許可、恒常許可ドメイン、認証情報差し替えルート、プロキシ URL です。

- `GET /` はコンソール画面を返す
- `GET /api/status` は画面と同じスナップショットを JSON で返す
- `POST /api/grants/revoke` は `grant_id` を指定して有効な許可を取り消す

承認・拒否は Discord ボタンだけで行い、コンソールからはできないようにしています。ログイン URL と秘密トークンはコンソールにも `/api/status` にも出しません。コンソールは tailnet 内からのみ到達できるため、閲覧や取り消しを絞る場合は tailnet の ACL を使います。`agent` から見える MCP の状態と大きな差はありません。

## Hermes の配置

`hermets_hermes` ロールが公式インストーラーを `agent` ユーザーとして実行し、コードを `~/.hermes/hermes-agent`、起動コマンドを `~/.local/bin/hermes`、データを `~/.hermes` に置きます。すべて `agent` 所有なので、`hermes update` による自己更新が sudo なしで動きます。プレイブックは `.hermes-bootstrap-complete` が存在する場合はインストールをスキップし、更新を Hermes 自身に任せます。Webapp 設定と MCP 設定の書き込みも初回ブートストラップ時だけに限定し、2 回目以降の実行では `~/.hermes` 配下を変更しません。Hermes gateway は OpenRC の `hermes-gateway` サービス (`supervise-daemon`) として `agent` で起動し、`/etc/hermets-agent/env` を読み込んで `hermes gateway run --external-supervisor` を実行します。

インストールと自己更新の通信は `HTTP_PROXY` / `HTTPS_PROXY` でゲートキーパープロキシを通します。そのため `hermets_hermes_update_allow_domains` のドメイン（GitHub、PyPI、Node.js、npm、uv 配布元など）を `policy.persistent_allow_domains` に自動で含めます。

## MCP 設定

`hermets_mcp` ロールは、`hermets_mcp_default_servers` と Vault の `hermets_mcp_servers` をマージし、初回ブートストラップ時に `~/.hermes/config.yaml` の `mcp_servers` を書き込みます。既定ではゲートキーパーの Unix socket を `socat` で stdio にブリッジする `hermets-gatekeeper` サーバーが入ります。2 回目以降の実行では Hermes 側の `mcp_servers` を変更しないため、エージェントが追加した MCP 登録は残ります。

HTTP サーバーに `credential` を書くと、Hermes 側にはプレースホルダーのヘッダーだけを書き、実トークンはゲートキーパーの `0600` シークレットファイルへ置きます。同時に URL のホストを恒常許可ドメインへ追加し、ゲートキーパーにヘッダー差し替えルートを登録します。ゲートキーパー側の恒常許可と認証情報ルートは毎回の実行で更新します。詳細は [mcp.md](mcp.md) を参照してください。

## remote-gpg-agent クライアント

`hermets_remote_gpg_agent` ロールは、`agent` ユーザーに `rga` クライアントと mTLS 用の証明書・秘密鍵を配置します。証明書と秘密鍵は Vault の PEM 値から書き、`~/.config/remote-gpg-agent/` を `0700`、各ファイルを `0600` にします。

git の `gpg.program` には `~/.local/bin/rga-gpg-sign` を設定し、`rga gpg-compat` 経由でリモート署名します。`rga` の通信は tailnet 上の `https://rga.<tailnet>.ts.net:8443` へ直接接続し、署名には PWA のパスキー承認を使います。詳細は [remote-gpg-agent.md](remote-gpg-agent.md) を参照してください。

## 状態ファイル

- `/var/lib/hermets-gatekeeper/grants.json`: 有効な許可を JSON で保存する。`0600`、`gatekeeper:gatekeeper`
- `/var/lib/hermets-gatekeeper/tailscale-status.json`: tsnet の状態、Tailscale IP、未認証時のログイン URL。`0600`
- `/var/lib/hermets-gatekeeper/tsnet/`: `tsnet` のノード状態
- `/etc/hermets-gatekeeper/ca.crt` と `ca.key`: MITM 用 CA。秘密鍵は `0600`
- `/etc/hermets-gatekeeper/secrets/<name>.token`: 差し替え対象の秘密トークン。`0600`
- `/etc/hermets-gatekeeper/config.yaml`: 設定。`0640 root:gatekeeper`
- `/etc/hermets-gatekeeper/nftables.nft`: `print-firewall` が生成したルール

保留中の承認リクエストはプロセス再起動で失われます。確定済みの期限内許可と恒常許可は `grants.json` から復元します。
