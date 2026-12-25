# Hermes の MCP 設定

Ansible は初回の Hermes ブートストラップ時に、Vault の `hermets_mcp_servers` から Hermes の `~/.hermes/config.yaml` の `mcp_servers` を生成します。Hermes が読む設定キーは `mcp_servers` で、サーバー名の下に stdio の `command`/`args`/`env`、または HTTP の `url`/`headers` を置きます。詳しいキーは upstream の MCP Config Reference に合わせています。

初回ブートストラップ (`.hermes-bootstrap-complete` がないとき) が終わると、プレイブックは `~/.hermes` 配下を変更しません。2 回目以降に `hermets_mcp_servers` を変更しても `mcp_servers` は書き換えず、エージェントが Hermes から追加した MCP 登録もそのまま残ります。MCP の追加・変更は `agent` から `hermes mcp add` などで行ってください。

一方、ゲートキーパー側の `persistent_allow_domains` と認証情報差し替えルートは、プレイブックを実行するたびに `hermets_mcp_servers`、`hermets_persistent_allow_domains`、`hermets_credentials` から更新されます。

## 既定で入るゲートキーパー MCP

`hermets_mcp_default_servers` に `hermets-gatekeeper` の stdio サーバーを定義しています。既定では次の設定が常にマージされます。

```yaml
hermets-gatekeeper:
  command: socat
  args:
    - "UNIX-CONNECT:/run/hermets-gatekeeper/mcp.sock"
    - STDIO
```

`hermets_mcp_servers` に同じ名前を書くと上書きできます。無効にしたい場合は `enabled: false` を設定します。MCP 設定全体を止めるには `hermets_mcp_enabled: false` にします。

## Vault の例

```yaml
hermets_mcp_servers:
  example-mcp:
    url: "https://mcp.example.com/mcp"
    credential:
      secret: "REPLACE_WITH_REAL_MCP_TOKEN"
    tools:
      resources: false
      prompts: false
  local-tool:
    command: "uvx"
    args: ["some-mcp-server"]
    env:
      SOME_TOKEN: "${env:SOME_TOKEN}"
```

`hermets_mcp_servers` の値は Hermes の `mcp_servers` にほぼそのまま書きます。ただし HTTP サーバーに `credential` を書いた場合、Ansible は次の処理を行います。

1. Hermes に渡す設定から `credential` キーを除く
2. `credential.header`（既定 `Authorization`）に `credential.placeholder`（既定 `Bearer HERMETS_REPLACE_THIS`）を入れた `headers` を生成する
3. URL のホストをゲートキーパーの `persistent_allow_domains` に追加する（`localhost`、ループバック、`.ts.net` は除く）
4. 実トークンを `/etc/hermets-gatekeeper/secrets/<name>.token` に `0600` で置き、ゲートキーパーのヘッダー差し替えルートを作る

`credential` の省略可能な項目は `name`、`hosts`、`header`、`placeholder`、`prefix` です。`name` は省略するとサーバー名を小文字にして `[a-z0-9_-]` 以外を `_` に置き換えた値になります。`hosts` は省略すると URL のホストを使います。`prefix` の既定値は `Bearer ` です。

実トークンは `headers` や `env` に直接書かず、`credential.secret` に置きます。stdio サーバーの環境変数に秘密が必要な場合は、Hermes の `.env` に実値を置き、設定には `${env:VAR}` を書く方法を使えます。

## 外部ホストとポート

外向き HTTP の MCP サーバーは、URL のホストがゲートキーパーの恒常許可に自動で入ります。プロキシの許可ポートは既定で 80 と 443 だけです。それ以外のポートを使う場合は `hermets_allowed_ports` に追加してください。

`NO_PROXY` には `.ts.net` が含まれるため、tailnet の `.ts.net` ホストへの HTTP はプロキシを通りません。そのため、`credential` を付けた HTTP サーバーに `.ts.net`、`localhost`、ループバックを指定するとプレイブックは検証で止まります。ヘッダー差し替えを使う場合は、プロキシを通るホスト名にしてください。tailnet 宛ての直接通信は nftables で許可されています。

## 反映と確認

初回のみ、プレイブックは Hermes の `hermes config set --force mcp_servers '<JSON>'` で `mcp_servers` を書き込み、`~/.hermes/config.yaml` を `agent` 所有の `0600` にします。2 回目以降はこの操作を行いません。

```sh
sudo -u agent -H sh -lc 'hermes mcp list --json'
sudo -u agent -H sh -lc 'hermes mcp test hermets-gatekeeper'
sudo -u agent -H sh -lc 'hermes config get mcp_servers --json'
```

実行中の Hermes セッションへ反映するときは `/reload mcp` を使うか、Hermes を再起動します。
