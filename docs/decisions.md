# 設計判断

## ゲートキーパーは Pure Go の単一バイナリにする

採用: `GOOS=linux`、`CGO_ENABLED=0` でビルドする `hermets-gatekeeper` バイナリに、Discord bot、MCP、HTTP(S) プロキシ、nftables ルール生成、tsnet をまとめます。

理由: Alpine の Cloud Init イメージへ配置する成果物を1ファイルにし、Go ランタイムや Python 仮想環境を持ち込まずに済みます。`tsnet` をプロセス内に埋め込むため、ゲートキーパーだけを独立した Tailscale ノードとして動かせます。

却下した案: Python や Node.js でゲートキーパーを書き、別プロセスで `tailscaled` を動かす方法。配布物と依存が増え、ホストの `tailscaled` とゲートキーパーのノードを分離しにくくなります。

## Go 1.27 系を要求する

採用: `go.mod` と Dockerfile で Go 1.27.4 以上を使います。現在採用している `tailscale.com` が Go 1.27 系を要求するためです。

却下した案: 古い `tailscale.com` に固定して Go 1.24 でビルドする方法。ビルド環境の選択肢は広がりますが、Tailscale の修正を取り込みにくくなります。

## Discord bot を承認基盤にする

採用: ゲートキーパーが Discord のチャンネルへ申請メッセージを投稿し、`allowed_user_ids` に含まれるユーザーのボタン操作だけで承認・拒否を決めます。承認依頼はメモリに置き、タイムアウトで失効させます。決定済みの許可は期限付きで `grants.json` に保存します。

理由: quagent と同じく、人間が Discord 上で内容を確認してから許可できます。ゲートキーパーに Web UI や別の認証基盤を追加せずに済みます。

却下した案: ゲートキーパー内で自動承認するルールや、Hermes 自身に許可リストを編集させる方法。侵害された Hermes が自分で許可を増やせるため、目的に反します。

## 承認者は恒久許可を明示確認つきで選べ、質問を返せる

採用: Discord の承認メッセージには常に「Approve」「Approve persistently」「Ask question」「Deny」を並べます。「Approve persistently」は確認モーダルを開き、`PERSIST` と入力したときだけ確定します。恒久許可にするかどうかは承認者が決め、Hermes 側の申請には恒久フラグを持たせません。確認なしの恒久許可はサーバ側でも拒否し、確認モーダルを通った決定だけを受け付けます。質問はモーダルで入力し、保留中の申請を許可・拒否ではなく `status: "question"` と `question` で申請側へ返します。Hermes は質問を読んで理由を直し、新しい申請として再提出します。

理由: 恒久許可は承認者の権限であり、エージェント側の指定や事前のポリシー設定で決まるべきではないためです。誤クリックによる期限なし許可の発行は確認モーダルと `PERSIST` の入力で防ぎます。許可・拒否のどちらでもない確認事項は質問として会話に返せます。質問で申請を閉じるので、同じ申請に対する承認との競合や二重処理を避けられます。質問だけでは許可を登録しないため、既存の認可境界は変わりません。

却下した案: 申請に `persistent: true` を付けた場合だけ恒久許可を出せるようにする方法や、設定 `allow_persistent_approval` で恒久許可自体を無効化する方法。どちらも、恒久許可を選ぶ承認者の明示的な決定をエージェント側の指定や設定で上書きしてしまいます。

却下した案: 質問を Discord のスレッド返信だけで行い、申請を開いたまま待つ方法。Hermes の MCP 呼び出しが質問を読めず、再申請の導線になりません。

## MCP は Unix ドメインソケットで提供し、stdlib で JSON-RPC を実装する

採用: `/run/hermets-gatekeeper/mcp.sock` を `0660 gatekeeper:hermets` で作り、改行区切りの JSON-RPC 2.0 を処理します。接続時に `SO_PEERCRED` で UID を確認します。Hermes が Unix socket を直接扱えない場合は `socat` で stdio にブリッジします。

理由: ネットワークに公開せず、ローカルの `agent` だけが申請ツールを呼べるようにするためです。MCP の stdio と同じ改行区切りに合わせると、`socat` 経由でそのまま話せます。

却下した案: MCP を TCP や tsnet で公開する方法。認証層が増え、ゲートキーパーの権限境界が広がります。

## ネットワーク制御は nftables の UID マッチと HTTP プロキシの二段構えにする

採用: nftables で `agent` UID の直接通信をループバック、tailnet、許可 DNS に限定し、HTTP/HTTPS は `HTTP_PROXY` / `HTTPS_PROXY` でゲートキーパーのループバックプロキシへ通します。ルールは `hermets-gatekeeper` が生成し、OpenRC の `start_pre` とデーモン起動時の両方で適用します。

理由: プロキシだけではプロキシを無視するクライアントを止められません。nftables だけではドメイン単位の許可や認証情報の差し替えができません。UID マッチなら、`agent` が非特権のままでもカーネル側で強制できます。

却下した案: 全通信を透過リダイレクトして TLS をすべて復号する方法。`SO_ORIGINAL_DST` の処理と全トラフィックの証明書信頼が必要になり、障害時の影響も大きくなります。既定では `credentials` に登録したホストだけを MITM し、他の許可ホストはトンネルします。

却下した案: `agent` を別ネットワーク名前空間に入れてゲートキーパーだけを出口にする方法。`tailscale` を Hermes 自身に使わせる要件と、OpenRC のサービス構成が複雑になります。

## 恒常 MCP は事前許可と Bearer 差し替えで扱う

採用: `policy.persistent_allow_domains` でホストを恒常許可し、`credentials` で `Authorization: Bearer HERMETS_REPLACE_THIS` を秘密トークンへ書き換えます。秘密は `gatekeeper` 所有の `0600` ファイルに置き、Hermes には見せません。MITM 対象は `credentials` に一致するホストだけです。

理由: quagent の「セッションごとに認可する」原則を維持しつつ、Hermes が常時使う MCP まで毎回承認させずに済みます。Bearer を Hermes に渡さずに済むため、Hermes の設定やメモリからトークンを抜けにくくできます。

却下した案: Hermes に実トークンをそのまま設定する方法。要件に反します。

却下した案: ゲートキーパーが MCP ごとに個別のローカル逆プロキシを立てる方法。クライアントが `HTTPS_PROXY` を解釈しない場合の代替にはなりますが、エンドポイントごとのポート管理と設定追加が必要です。まずは標準的なフォワードプロキシと MITM で実装し、必要なら拡張します。

## Tailscale を2ノードに分ける

採用: ホストの `tailscaled` を `hermets-agent` として Hermes 用に使い、`hermets-gatekeeper` は `tsnet.Server` で `hermets-gatekeeper` ノードとして参加させます。ゲートキーパーの tsnet は auth key を必須にせず、未設定なら tsnet のログイン URL をサービスログと `0600` の状態ファイルへ書き出して URL 認証します。認証後は状態を `/var/lib/hermets-gatekeeper/tsnet` に保持します。

理由: ゲートキーパーがホストの Tailscale ノードを共有すると、ノードの鍵や ACL の都合が Hermes と混ざります。別ノードにすると、ゲートキーパーの管理エンドポイントと Hermes の tailnet 利用を分けられます。auth key を Vault に必須で置かずに済むため、初回だけブラウザで URL 認証できます。無人構築が必要な場合は auth key を設定する経路も残します。ログイン URL は `agent` 向け MCP には返さず、`get_tailscale_status` では状態と IP だけを公開します。

## Alpine と OpenRC を対象にする

採用: APK、OpenRC の `/etc/init.d/hermets-gatekeeper`、`supervise-daemon` を使います。cloud-init では `maintainer` だけを先に作り、残りのユーザーとパッケージは Ansible で冪等に適用します。

却下した案: systemd 前提のユニットファイル。Alpine Cloud Init イメージの標準構成と合いません。

## Python を入れるなら uv も入れる

採用: `python3` と `py3-pip` を APK で導入し、パッケージロールで `pip3 install uv` を実行して `uv` を追加します。

理由: Python 製の MCP サーバーやツールを `uv` / `uvx` で扱えるようにするためです。`uv` の Alpine パッケージがあるバージョンに依存せず、Alpine 3.20 でも導入できます。

## Hermes 本体を agent ユーザーとして導入する

採用: 公式インストーラーを Ansible から `agent` ユーザーとして実行し、コードを `~/.hermes/hermes-agent`、コマンドを `~/.local/bin/hermes`、データを `~/.hermes` に置きます。`.hermes-bootstrap-complete` が存在すればプレイブックの再実行ではスキップし、更新は `hermes update` に任せます。Webapp 設定と MCP 設定も初回ブートストラップ時だけ書き込み、2 回目以降は `~/.hermes` 配下を変更しません。インストールと更新の通信はゲートキーパーのプロキシを通し、`hermets_hermes_update_allow_domains` のドメインを恒常許可します。

理由: すべて `agent` 所有にすることで、Hermes 自身が sudo なしで自己更新できます。root でインストールすると FHS 配置になって書き込み権限が root に残り、自律更新の要件に合いません。公式インストーラーは git チェックアウトと `uv` の仮想環境を作るため、`hermes update` の想定レイアウトとも一致します。

却下した案: `uv tool install hermes-agent` で PyPI の wheel を入れる方法。配置は軽くなりますが、公式インストーラーが作る git レイアウトや検出されるインストール方式とずれる可能性があります。

## remote-gpg-agent はクライアントだけを置く

採用: `agent` ユーザーに upstream の `rga` クライアントを置き、mTLS 用の CA 証明書・クライアント証明書・秘密鍵・署名鍵 fingerprint を Vault から配置します。git の `gpg.program` は `~/.local/bin/rga-gpg-sign` にして、コミット署名を `rga gpg-compat` へ委譲します。

理由: 署名サーバとパスキー管理は upstream の別ホスト配備に任せ、hermets 側は端末認証と git 設定だけを冪等に管理するためです。秘密鍵は `0600`、設定ディレクトリは `0700` にして `agent` 所有にします。

却下した案: hermets ホストに remote-gpg-agent サーバも同居させる方法。upstream は Tailscale サイドカー付きの別ホスト配備を前提にしており、Alpine の OpenRC と Docker Compose の管理が重なります。

## Hermes の MCP 設定は初回だけ Vault から生成する

採用: Vault の `hermets_mcp_servers` を初回ブートストラップ時に Hermes の `mcp_servers` へ反映し、HTTP サーバーの `credential` からゲートキーパーの恒常許可とヘッダー差し替えを生成します。2 回目以降は `~/.hermes/config.yaml` を変更せず、エージェントが Hermes から追加した MCP 登録を残します。ゲートキーパー側の恒常許可と認証情報ルートは毎回更新します。

理由: MCP サーバーの追加・削除を Vault とプレイブックだけで再現でき、実トークンを Hermes の設定ファイルへ置かずに済むためです。ゲートキーパーは Hermes の stdio サーバーとして既定で設定します。初回以後の Hermes 設定はエージェントの自己管理に任せ、再実行で上書きしないためです。

却下した案: 再実行のたびに `hermes config set mcp_servers` で全件を置き換える方法。エージェントが追加した MCP 登録や Webapp の Host 設定が吹き飛びます。サンプル JSON を手で `~/.hermes/config.yaml` に転記する方法は、MCP のドメイン許可と差し替えルートが Hermes 設定と二重管理になり、更新漏れが起きます。

## Web コンソールは tailnet の既存リスナーに載せる

採用: `tsnet` の `:8080` リスナーに、単一 HTML に CSS と JavaScript を埋め込んだ Web コンソールを追加します。`/` で状態を表示し、`/api/status` で JSON を返し、`POST /api/grants/revoke` で有効な許可だけを取り消せます。承認・拒否は Discord に限定し、ログイン URL と秘密トークンは出しません。

理由: 別ポートや別プロセスを増やさずに tailnet 経由で状態を確認できます。静的アセットを外部から読み込まないため、ゲートキーパーに追加の配布物が要りません。

却下した案: コンソールから申請を承認できるようにする方法。Discord の承認者リストとは別の認可経路ができ、tailnet 内の誰でも許可を増やせる状態になります。
