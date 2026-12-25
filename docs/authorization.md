# 認可

## Discord bot を承認基盤にする理由

Hermes は自分で外向き通信を要求できますが、その要求をそのまま許可すると「ネットつなぎ放題」と同じになります。quagent の認可モデルに合わせて、`hermets-gatekeeper` は申請を Discord のチャンネルへ投稿し、許可された人間がボタンで判断する形にしています。Discord bot のトークンとチャンネル ID、承認できるユーザー ID は Ansible Vault で管理します。

## 申請から許可まで

1. Hermes が MCP の `request_network_access` を呼ぶ
2. `hermets-gatekeeper` がリクエスト ID、ドメイン、理由、要求 TTL、セッション ID を埋め込んだメッセージを Discord に投稿する
3. `discord.allowed_user_ids` に含まれるユーザーが「Approve」「Approve persistently」「Ask question」「Deny」のいずれかを押す
4. Approve の場合は `authorization.Manager` に許可が登録され、MCP の呼び出しが結果を返す
5. プロキシは `policy.persistent_allow_domains` と有効な許可の両方を見て接続を許可する

「Approve persistently」ボタンは、申請に `persistent: true` が付いているかどうかにかかわらず常に表示されます。押すと確認モーダルが開き、`PERSIST` と入力して送信したときだけ恒久許可として承認します。期限なしの許可を発行するかは `discord.allow_persistent_approval` でも決まり、`false` のときは ephemeral メッセージで拒否されて申請は保留のまま残ります。既定では無効です。申請側が `persistent: true` を付けた場合も、この設定が `false` なら申請自体が拒否されます。

申請側が `persistent: true` を付けていない申請では、確認モーダルを通らない恒久許可はサーバ側でも受理しません。`allow_persistent_approval: true` のときに承認者が確認モーダルで明示的に確認した場合だけ、期限なしの許可へ拡大できます。

承認ユーザーの一覧にないユーザーがボタンを押した場合、ephemeral メッセージで拒否され、リクエストの状態は変わりません。同じリクエストを二重に承認すると `request not found` になります。

タイムアウト（既定 5 分）で申請は失敗し、Discord メッセージのボタンが外れて「denied / timeout」に更新されます。トークンや秘密は Discord に投稿しません。

## 質問を返す (リテイク)

「Ask question」を押すと質問文を入力するモーダルが開きます。承認者は許可も拒否も決めずに、確認したいことや修正してほしいことを質問として返せます。質問を送ると保留中の申請は終了し、Discord メッセージは質問内容を表示する状態に更新されます。

MCP の `request_network_access` は `approved: false`、`status: "question"`、`question` を含む結果を返します。Hermes は質問を読んで理由やドメインを直し、`request_network_access` を呼び直して再申請します。再申請は新しいリクエスト ID と新しい Discord メッセージになります。質問を返しただけでは許可は登録されません。

質問の操作も `discord.allowed_user_ids` に含まれるユーザーだけが実行できます。モーダルを開いた時点では申請の状態は変わらず、質問を送信した時点で保留中の申請が終了します。空の質問は送信できません。

## 許可の期限

- `discord.default_ttl`: 申請で TTL を指定しなかった場合の期限（既定 1 時間）
- `discord.max_ttl`: 申請 TTL の上限（既定 24 時間）。超えた要求は上限に丸める
- `discord.request_timeout`: Discord の応答を待つ時間（既定 5 分）
- `discord.allow_persistent_approval`: 期限なしの承認を許可するか（既定 `false`）。`false` でもボタンは表示され、押すと拒否される

どの許可もドメインの完全一致、IP アドレス、または `*.example.com` 形式のワイルドカードで判定します。ワイルドカードはサブドメインだけに一致し、`example.com` 自体には一致しません。

## 恒常的に使う MCP の扱い

Hermes が常時使う MCP は、セッションごとに Discord で押すより、事前に許可したエンドポイントとして運用するほうが現実的です。その場合は次の2つを設定します。

```yaml
policy:
  persistent_allow_domains:
    - mcp.example.com
credentials:
  - name: example-mcp
    hosts:
      - mcp.example.com
    secret_file: /etc/hermets-gatekeeper/secrets/example-mcp.token
```

`persistent_allow_domains` はネットワーク到達を恒常許可します。`credentials` はそのホスト向けの認証ヘッダーを差し替えます。両方を設定しないと、MCP のホストへ到達できてもトークンが書き換わらず、プレースホルダーのまま上流へ送ろうとしてプロキシが拒否します。

恒常許可ドメインを追加するときは Ansible Vault の `hermets_persistent_allow_domains` と、必要なら `hermets_credentials` を更新してプレイブックを再実行します。Hermes の MCP サーバーを `hermets_mcp_servers` に定義し、HTTP サーバーへ `credential` を付けた場合は、その URL ホストの恒常許可と認証情報ルートが自動で追加されます。詳細は [mcp.md](mcp.md) を参照してください。

## MCP ツールの引数

### `request_network_access`

| 引数 | 必須 | 説明 |
| --- | --- | --- |
| `domains` | はい | 完全なホスト名、IP、または `*.example.com` の配列（最大 20） |
| `reason` | はい | 承認者に表示する理由（最大 1000 文字） |
| `ttl_seconds` | いいえ | 希望する期限（秒）。サーバーの上限に丸める |
| `persistent` | いいえ | 期限なしの許可を要求する。`discord.allow_persistent_approval: false` では失敗する |
| `session_id` | いいえ | 監査用のセッション ID。省略時は接続ごとのランダム ID |

結果は `request_id`、`approved`、`status`、`domains` を返します。`status` は `approved`、`denied`、`question` のいずれかです。許可された場合は `grant_id`、`persistent`、`expires_at`、`approver_id` を返します。`status` が `question` の場合は `question` と `approver_id` を返し、許可は登録されません。拒否と質問はツールエラーではなく通常の結果として返ります。承認者が申請に `persistent: true` を付けずに「Approve persistently」を押した場合は確認モーダルが開き、`allow_persistent_approval: true` で `PERSIST` を入力したときだけ恒久許可として扱います。

### `list_network_access`

`persistent_allow_domains` と有効な `grants` を返します。期限切れの許可はここで削除され、状態ファイルにも保存し直されます。

### `revoke_network_access`

`grant_id` を指定して許可を取り消します。恒常許可ドメインは設定ファイル側なのでこのツールでは消せません。

### `list_credential_routes`

`proxy_url`、各ルートの `name`、`hosts`、`header`、`placeholder` を返します。実際のトークンや秘密ファイルのパスは返しません。

### `get_tailscale_status`

埋め込み tsnet ノードの `enabled`、`hostname`、`state`、`tailscale_ips`、`error` を返します。ログイン URL は返しません。認証 URL はホスト上の状態ファイルとログだけで確認します。

## Discord ボットの設定

Discord Developer Portal で bot を作り、Message Content Intent は不要です。必要なのはギルドのチャンネルへメッセージを投稿する権限と、ボタンのインタラクションを受け取る権限です。`hermets-gatekeeper` は `IntentsGuilds | IntentDirectMessages` だけを要求します。

Discord を無効にした構成 (`discord.enabled: false`) では、`request_network_access` は「discord approvals are disabled」で失敗します。恒常許可ドメインと認証情報差し替えだけで動かしたい検証向けの設定ですが、本番では無効にしないでください。

## Web コンソールと認可

Web コンソールの `POST /api/grants/revoke` は有効な許可を取り消せますが、新しい許可を作成したり承認待ちを承認したりはできません。認可の判断は常に Discord の承認ユーザーが行います。コンソールは tailnet 内にだけ公開されるため、状態を見せたくない相手が tailnet にいる場合は ACL で制限してください。
