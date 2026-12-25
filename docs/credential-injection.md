# 認証情報の差し替え

## 目的

恒常的に使いたい MCP の中には Bearer トークンが必要なものがあります。Hermes に実トークンを渡すと、Hermes の設定ファイル、環境変数、プロセスメモリ、ログのいずれかから抜き出せます。そのため Hermes にはプレースホルダーだけを見せ、`hermets-gatekeeper` が上流へ送る直前に実際のヘッダーへ書き換えます。

```text
Hermes
  ├─ HTTPS_PROXY=http://127.0.0.1:18080
  └─ Authorization: Bearer HERMETS_REPLACE_THIS
            │
            ▼
hermets-gatekeeper (gatekeeper)
  ├─ ホストが恒常許可・期限付き許可の対象か確認
  ├─ 対象ホストなら TLS を終端して HTTP ヘッダーを検査
  ├─ Authorization を "Bearer <実トークン>" に書き換え
  └─ 上流の証明書を検証して転送
            │
            ▼
mcp.example.com
```

## 対象ホストの登録

`hermets_credentials`（Ansible 変数）に、差し替えるホストと秘密の組み合わせを書きます。

```yaml
hermets_persistent_allow_domains:
  - mcp.example.com
hermets_credentials:
  - name: example-mcp
    hosts:
      - mcp.example.com
    header: Authorization
    placeholder: "Bearer HERMETS_REPLACE_THIS"
    prefix: "Bearer "
    secret: "REPLACE_WITH_REAL_TOKEN"
```

Ansible は秘密を `/etc/hermets-gatekeeper/secrets/example-mcp.token` に `0600 gatekeeper:gatekeeper` で書き、`config.yaml` にはパスだけを書きます。`secret` は `ansible-vault` で暗号化した `vault.yml` に置きます。

設定で省略した場合の既定値は次のとおりです。

- `header`: `Authorization`
- `placeholder`: `Bearer HERMETS_REPLACE_THIS`
- `prefix`: `Bearer `（末尾に空白）

同じホストとヘッダーの組み合わせを複数のルートへ登録すると設定検証で失敗します。ワイルドカードと完全一致が重なる場合は、完全一致を優先します。

## LLM API キーも同じ仕組みで隠す

LLM の API キーも Hermes に見せず、ゲートキーパーのプロキシで差し替えられます。OpenAI 互換プロバイダーは `Authorization: Bearer <API_KEY>` を送るので、Hermes の環境や設定にプレースホルダーだけを置きます。

```yaml
hermets_persistent_allow_domains:
  - api.openai.com
hermets_credentials:
  - name: llm-openai
    hosts:
      - api.openai.com
    header: Authorization
    placeholder: "Bearer HERMETS_REPLACE_THIS"
    prefix: "Bearer "
    secret: "sk-REPLACE_WITH_REAL_KEY"
```

Hermes 側の `OPENAI_API_KEY` は `HERMETS_REPLACE_THIS` にします。SDK が付ける `Bearer ` と合わせて、プロキシの既定プレースホルダーと一致します。Anthropic のように `x-api-key` ヘッダーへキーだけを入れるプロバイダーは、`header: x-api-key`、`placeholder: "HERMETS_REPLACE_THIS"`、`prefix: ""` にします。`prefix` に空文字を書くと、余分な `Bearer ` を付けません。

対象ドメインは恒常許可に追加するか、Discord 承認で期限付き許可を取ります。API キーの実値は `/etc/hermets-gatekeeper/secrets/` にだけ置き、Hermes の `.env` や `config.yaml` には書きません。

## MITM の範囲

プロキシは `CONNECT` を受けたとき、対象ホストが `credentials` のどれかに一致する場合だけ TLS を終端します。一致しない許可ホストは TLS を検査せず、そのまま TCP トンネルします。すべての HTTPS を復号するわけではありません。

MITM 対象ホストでは、リクエストのヘッダー値が `placeholder` と完全に一致するときだけ、`prefix + secret` に置き換えます。プレースホルダーが残ったまま上流へ転送されることはありません。差し替え対象のないホストへ既定のプレースホルダーを送ると、プロキシは `502` を返します。

TLS 終端には `hermets-gatekeeper gen-ca` が作る ECDSA P-256 の専用 CA を使います。ホストごとのサーバー証明書は実行時に生成してメモリにキャッシュします。CA 秘密鍵は `/etc/hermets-gatekeeper/ca.key` の `0600 gatekeeper:gatekeeper` で、`gatekeeper` 以外は読めません。上流への接続では通常の TLS 検証を行い、証明書検証を無効化しません。

## Hermes 側の CA 信頼

Ansible は CA 証明書を `/usr/local/share/ca-certificates/hermets-gatekeeper-ca.crt` に置き、すぐに `update-ca-certificates` を実行して `/etc/ssl/certs/ca-certificates.crt` のシステムトラストストアへ追加します。`/etc/hermets-agent/env` では、Node.js 用に `NODE_EXTRA_CA_CERTS` をこの CA ファイルへ向け、OpenSSL 系の `SSL_CERT_FILE`、`REQUESTS_CA_BUNDLE`、`CURL_CA_BUNDLE` は公開ルートも含むシステムバンドル `/etc/ssl/certs/ca-certificates.crt` へ向けます。

Hermes を起動するサービスやシェルで `/etc/hermets-agent/env` を読み込ませてください。Hermes が独自の CA バンドルを使う場合は、その設定からシステムのバンドルまたは上記の証明書を参照させます。

## Hermes 側の MCP 設定

Ansible は初回ブートストラップ時に Vault の `hermets_mcp_servers` から `~/.hermes/config.yaml` の `mcp_servers` を生成します。2 回目以降は Hermes 側の設定を変更しません。ゲートキーパーの stdio サーバーと、ヘッダー差し替えを使う HTTP サーバーの組み合わせは次のようになります。

```yaml
hermets_mcp_servers:
  example-mcp:
    url: https://mcp.example.com/mcp
    credential:
      secret: REPLACE_WITH_REAL_TOKEN
    tools:
      resources: false
      prompts: false
```

この定義から Hermes には次の設定が書かれ、`credential` は取り除かれます。

```yaml
mcp_servers:
  hermets-gatekeeper:
    command: socat
    args:
      - UNIX-CONNECT:/run/hermets-gatekeeper/mcp.sock
      - STDIO
  example-mcp:
    url: https://mcp.example.com/mcp
    headers:
      Authorization: Bearer HERMETS_REPLACE_THIS
    tools:
      resources: false
      prompts: false
```

同時に `mcp.example.com` がゲートキーパーの恒常許可に入り、実トークンを差し替える認証情報ルートが `/etc/hermets-gatekeeper/secrets/` に作られます。`/etc/hermets-agent/examples/mcp-servers.example.yaml` にも最小例があります。設定の書式は [mcp.md](mcp.md) を参照してください。

この仕組みが動くには、Hermes の HTTP クライアントが `HTTPS_PROXY` を解釈し、`mcp.example.com` が `NO_PROXY` に含まれないことが必要です。Node.js、Python requests、curl、Go の標準 HTTP クライアントは `HTTPS_PROXY` を解釈します。独自 HTTP スタックを持つ MCP クライアントは解釈しない場合があるので、その場合はプロキシを明示的に指定できるクライアントを使うか、接続先を変える必要があります。

`agent` の `NO_PROXY` には `.ts.net` が含まれています。そのため `hermets_mcp_servers` の `credential` には `.ts.net`、`localhost`、ループバックのホストを指定できません。tailnet 宛ての通信は nftables で直接許可されているため、プロキシを通らない経路ではプレースホルダーがそのまま上流へ届いて失敗します。実トークンが漏れることはありません。

## ログとエラー

プロキシは差し替えたヘッダーの値をログへ出しません。リクエスト失敗時は対象ホストとエラーだけを記録します。`list_credential_routes` はホスト、ヘッダー名、プレースホルダー、プロキシ URL を返しますが、実トークンと秘密ファイルのパスは返しません。

秘密ファイルを読み込む処理は、ファイルが通常ファイルで、グループとその他に読み取り権限がないことを確認します。権限が緩いファイルは起動時にエラーになります。
