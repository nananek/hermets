# 設計判断

## ゲートキーパーは Pure Go の単一バイナリにする

採用: `GOOS=linux`、`CGO_ENABLED=0` でビルドする `hermets-gatekeeper` バイナリに、Discord bot、MCP、HTTP(S) プロキシ、nftables ルール生成、tsnet をまとめます。

理由: Alpine の Cloud Init イメージへ配置する成果物を1ファイルにし、Go ランタイムや Python 仮想環境を持ち込まずに済みます。`tsnet` をプロセス内に埋め込むため、ゲートキーパーだけを独立した Tailscale ノードとして動かせます。

却下した案: Python や Node.js でゲートキーパーを書き、別プロセスで `tailscaled` を動かす方法。配布物と依存が増え、ホストの `tailscaled` とゲートキーパーのノードを分離しにくくなります。

## Go 1.26 系を要求する

採用: `go.mod` と Dockerfile で Go 1.26 系を使います。現在採用している `tailscale.com` が Go 1.26.3 以上を要求するためです。

却下した案: 古い `tailscale.com` に固定して Go 1.24 でビルドする方法。ビルド環境の選択肢は広がりますが、Tailscale の修正を取り込みにくくなります。

## Discord bot を承認基盤にする

採用: ゲートキーパーが Discord のチャンネルへ申請メッセージを投稿し、`allowed_user_ids` に含まれるユーザーのボタン操作だけで承認・拒否を決めます。承認依頼はメモリに置き、タイムアウトで失効させます。決定済みの許可は期限付きで `grants.json` に保存します。

理由: quagent と同じく、人間が Discord 上で内容を確認してから許可できます。ゲートキーパーに Web UI や別の認証基盤を追加せずに済みます。

却下した案: ゲートキーパー内で自動承認するルールや、Hermes 自身に許可リストを編集させる方法。侵害された Hermes が自分で許可を増やせるため、目的に反します。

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

採用: ホストの `tailscaled` を `hermets-agent` として Hermes 用に使い、`hermets-gatekeeper` は `tsnet.Server` で `hermets-gatekeeper` ノードとして参加させます。auth key も別にします。

理由: ゲートキーパーがホストの Tailscale ノードを共有すると、ノードの鍵や ACL の都合が Hermes と混ざります。別ノードにすると、ゲートキーパーの管理エンドポイントと Hermes の tailnet 利用を分けられます。

## Alpine と OpenRC を対象にする

採用: APK、OpenRC の `/etc/init.d/hermets-gatekeeper`、`supervise-daemon` を使います。cloud-init では `maintainer` だけを先に作り、残りのユーザーとパッケージは Ansible で冪等に適用します。

却下した案: systemd 前提のユニットファイル。Alpine Cloud Init イメージの標準構成と合いません。

## Hermes 本体はこのリポジトリでインストールしない

採用: 環境（ユーザー、パッケージ、プロキシ、CA、MCP、Tailscale）を整え、Hermes の配置と起動は `agent` ユーザー側の運用に任せます。

理由: Hermes の配布方法やバージョン、設定形式は利用環境で変わり、このリポジトリの責務を超えます。`/etc/hermets-agent/env` と MCP 設定例を用意することで、Hermes 側の設定作業を小さくしています。
