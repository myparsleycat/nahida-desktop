# Nahida Agent

## モデルを接続する

1. [設定 → Nahida Agent](./settings#nahida-agent) でプロバイダーを選び、モデルを選択するか ID を入力します。
2. API キーを入力するか、対応プロバイダーで ChatGPT にログインします。Claude のサブスクリプションは以下の手順で接続します。カスタムの場合はプロトコル、エンドポイント、画像入力への対応も確認します。
3. **接続テスト**で応答を確認してから保存します。ナビゲーションレールに Nahida Agent が表示されることを確認します。

### Claude のサブスクリプション

プロバイダーに **Claude** を指定し、**Claude でログイン**を選択します。ブラウザーで契約中のアカウントにログインし、モデルを選んで **接続テスト**の後に保存します。接続テストと会話はプランの利用量に含まれます。**Anthropic** プロバイダーでは API キーを使用します。

## 個別の MOD を確認する

[MOD マネージャー](./mod-manager/)で MOD を右クリックし、ツールから **Nahida Agent** を選びます。入力欄の下に MOD 名が表示されます。ナビゲーションレールから開くと全ゲームの Mods フォルダーが対象です。**新しいチャット**でも現在の範囲が維持されます。

> この MOD の INI ファイルからトグルキーを探し、各キーの定義元のファイルとセクションを教えてください。ファイルは変更しないでください。

画像入力対応モデルには 1 メッセージに最大 4 枚（各 5 MB まで）添付できます。プロバイダーに送信する前に個人情報を取り除いてください。

## 変更を承認する前に

変更を承認する前に、まず[バックアップ](./backup)を作成してください。対象と操作を確認したうえで、**一度だけ承認**または**拒否**を選びます。Python と PowerShell のスクリプトは Windows アカウントの権限で実行されるため MOD フォルダー外にもアクセスでき、有効な MCP ツールは自動で実行されます。

**この時点まで戻す**で戻るのは会話だけです。**変更したファイルは復元されません。** 任意の**トレーニングデータとして提供**に同意すると、会話、推論、ツールの入力と結果、画像、会話の基本情報が Nahida サーバーに送信されます。

## エージェントから XXMI に接続する

### エージェント連携

**設定 → Nahida Agent → XXMI エージェント連携** で Nahida Agent、Codex、Claude Code、Antigravity のいずれかを選択します。外部クライアントではユーザー全体またはプロジェクトを指定し、パス、XXMI MCP、権限、スキルを確認して **適用** を押します。Desktop を起動したままクライアントを再起動し、必要に応じて設定を承認します。接続テストは Desktop の応答を確認します。実際の接続数は状態を更新して確認します。

[Antigravity](https://antigravity.google/docs/mcp/) の `mcp_config.json` と `skills` フォルダーは、ユーザー全体では `~/.gemini/config/` に、プロジェクト単位ではプロジェクトの `.agents/` に保存されます。Codex と Antigravity はプロジェクトの `.agents/skills/` を共有するため、Codex 連携ですでに XXMI スキルを管理している場合は、Antigravity では XXMI MCP のみを有効にします。

Desktop はユーザー全体の MCP サーバーを `xxmi`、プロジェクト用のサーバーを `xxmi-project` として登録します。両方のサーバーを同時に使用できます。Desktop で以前 `xxmi` として登録したプロジェクトのサーバー名を変更するには、対象のプロジェクトを選択して **適用** を押し、Antigravity を再起動します。

内蔵エージェントはメモリ内で接続します。外部クライアントは同じ Windows アカウントで Desktop を標準入出力モードで起動します。権限は連携ごとに設定します。プロジェクト設定には実行ファイルのパスと登録 ID が含まれるため、共有前に確認してください。既存の `xxmi` 設定を維持してスキルだけを追加できます。

基本の 5 スキルで診断、キャプチャ、リソース解析、性能測定、変更の検証を行えます。自動更新は Desktop 起動時に実行されます。**適用** で不足ファイルや実行パスを修復できます。**登録を解除** しても編集済みファイルは残ります。設定を読み取れない場合は **連携記録を削除** でファイルを残したまま権限を取り消せます。

### HTTP 手動接続

1. **設定 → Nahida Agent → XXMI MCP 手動接続 (HTTP)** でサーバーを有効にし、権限を選択して **適用** を押します。初期設定では無効です。トークンを使用する全クライアントに同じ権限が付与されます。
2. **トークンをコピー** を選択し、クライアントの起動環境で `NAHIDA_MCP_TOKEN` に設定します。プロジェクトファイルやチャットにトークンを貼り付けないでください。
3. [Codex](https://developers.openai.com/codex/mcp/) では **Codex の設定をコピー** を選択し、設定を `~/.codex/config.toml` に追加します。[Claude Code](https://code.claude.com/docs/en/mcp) では **Claude Code の設定をコピー** を選択し、設定をプロジェクトの `.mcp.json` にマージします。
4. クライアントを再起動し、`xxmi_get_access` で権限を確認します。

同じ PC で Desktop を起動したままにします。既定の接続先は `http://127.0.0.1:17842/mcp` です。ポートが使用中の場合は変更し、設定を再度コピーします。設定を適用すると接続が切れます。トークンの再発行後は環境変数を更新し、各クライアントを再起動します。**状態を更新** で現在のセッションを確認できます。リクエストごとに接続するクライアントはセッションを維持しません。

### 実行中のゲームを調べる

対応 DLL でゲームを起動すると、Desktop は既存の GameLink 接続をオーバーレイと MCP クライアントで共有します。`xxmi_list_sessions` で接続中のゲームの `session` を取得し、各ツールに渡します。再接続後は ID を再取得します。`xxmi_get_session` で DLL のバージョン、描画 API、対応機能を確認できます。

- **読み取り** · `xxmi_get_active_mods` と `xxmi_get_key_bindings` で MOD とキー設定を調べます。`filter` で検索し、次のページの `offset` に `next_offset` を指定します。変更前に `xxmi_get_variables` と `xxmi_get_toggle_locks` で状態を確認します。
- **操作** · `xxmi_set_variables` は保存済みの設定を変更する場合があります。各値と `matches` を確認します。`xxmi_set_toggle_lock` は解除またはゲーム終了までサブフォルダーにも適用されます。`xxmi_reload_config` で再読み込みが完了したら、読み取り権限で `xxmi_get_diagnostics` を実行して同じフレームの診断結果を確認します。タイムアウト後は状態を確認してから再試行します。
- **画面** · `xxmi_capture_screen` はクライアント領域を PNG で返します。`region` の `x`、`y`、`width`、`height` は物理ピクセル単位です。最小化したウィンドウは先に元に戻します。

### イベントの待機と一時的な変更

**読み取り**権限で操作前に `xxmi_subscribe` を呼び出します。`session` と `kinds` を指定し、変数の変更は `names` と目標の `value` で絞り込めます。すべてのゲームの接続と切断を監視する場合はセッションを省略します。`xxmi_read_events` に購読 ID を渡し、返された `cursor` を次の `after` に指定します。`wait_ms` は最大 45000 です。`collect` を有効にすると指定期間のイベントを収集します。購読ごとに直近 256 件を保持します。`lost` が真の場合は状態を再取得します。有効な MOD とキー割り当ての確認間隔は 500 ms のため、短時間の変化は検出できない場合があります。診断情報は再読み込み時に更新されます。終了時に `xxmi_unsubscribe` で解除します。5 分間読み取らなかった購読は失効します。

**制御**権限と `variable_trials` がある場合は、`xxmi_begin_trial` に `variables` と `duration_ms`（100～300000）を渡します。返された非公開の `trial` ID と元のセッションで `xxmi_end_trial` を呼び出します。ゲームごとに同時に実行できる試行は 1 件です。DLL は一時的な値を永続設定に保存しません。後から変更された `preserved` の値は保持されます。設定の再読み込みで試行は終了します。描画停止中の期限切れや Desktop の切断は描画再開時に処理されます。ステートレスクライアントは ID を非公開で保持し、明示的に解除します。復元を確認できない場合は次の変更前に変数を再取得します。

### ハンティングとフレーム解析

ハンティングの制御と描画データの収集を許可します。起動時から追跡するには `[Hunting] hunting=1` を設定します。`xxmi_get_hunting` と `xxmi_get_analysis` で状態を確認します。D3D11 のキャプチャコンテキストがない場合はゲームの再起動が必要です。

1. `xxmi_hunt` に `action=begin` を渡し、返された `hunt` ID を非公開で保管します。`kind=ps` でピクセルシェーダーを調べ、`select` と `target_id` で選択するか、`next` と `previous` で移動します。`mode` で表示方法を変更し、`mark` で設定済みのシェーダーダンプを実行します。
2. `xxmi_start_analysis` に `hunt` と使用中の `trial` を渡します。ログのみの場合は `resources` を省略します。`ib`、`vb`、`cb`、`texture`、`rt_uav`、`depth` を選び、`shader`、`first_draw`、`last_draw` で絞り込めます。上限は60フレーム、リソース収集の試行4096回、読み戻し512 MiBです。保存容量はこれを超える場合があります。
3. `xxmi_get_analysis` に `capture` を渡します。`xxmi_cancel_analysis` で中止した場合も保存の終了を待ちます。`detail` で欠落や上限超過を確認し、`xxmi_list_analysis_files` で結果を取得します。ファイルはインポーターのキャプチャフォルダーに残ります。
4. 変数の一時変更を終了し、`action=end` でハンティングの状態を復元します。操作するたびに有効期限が2分に更新されます。

### キャプチャした描画の解析

`xxmi_get_analysis` で処理の終了を確認し、`xxmi_list_captures` で一覧を取得します。接続中は開始から30分間、最大16件を保持します。ステートレスクライアントは `captures` に保管した非公開 ID を指定します。期限が切れてもファイルは残ります。

1. `xxmi_search_draws` で16桁の `shader`、8桁のリソース `hash` または `slot` を指定します。先頭のゼロも含めます。`index` と `vertex` で記録範囲内の位置を検索できます。`xxmi_get_draw` で呼び出しとバインドを確認します。D3D11 はログ開始後の変更を追跡します。MOD コマンドにはオーバーライド名だけが残る場合があります。D3D12 と Vulkan の記録順序は GPU 実行順序と異なる場合があります。
2. `xxmi_search_bindings` で `file_format=dds` を指定し、画像を検索します。ログの指紋を `reference` に渡すと類似度順に取得できます。v1 ではテクスチャの読み込み前に `[Rendering] analyse_fingerprints=1` を設定します。`xxmi_fingerprint_distance` は v1 の64バイトの絶対差の合計または dHash の異なるビット数を返します。
3. `session`、`capture` とバインドの `resource` を指定します。`xxmi_read_resource` は最大64 KiBを読み込み、`xxmi_preview_texture` は RGB または単一チャンネルの PNG を返します。DDS 内の `mip` と `layer` を選択できます。`xxmi_compare_textures` で `before` と `after` を比較します。ビュー形式、ミップ選択、後続の書き込みによって実行時の値と異なる場合があります。

ログが256 MiB、呼び出しが5万件、バインドが15万件に達した場合は範囲を絞ります。DDS は最大128 MiB、ベースミップ16,777,216画素の2D画像に対応します。必要に応じて索引を作成し、最近使った2件を保持します。

### バッファ、シェーダー、コマンドの分析

事前に `xxmi_get_analysis` の `metadata` を確認します。対応している場合は描画範囲を絞り、`resources=["ib","vb","cb"]`、`formats=["buf"]`、`metadata=["bindings","commands"]` を指定します。旧 DLL では `metadata` を省略し、`buf` と `txt` を指定してメッシュのレイアウトを記録します。完了後に欠落したリソースを確認します。

- `xxmi_inspect_buffer` は描画が参照する頂点を調べます。`preview="uv"` または `"front"` で PNG を取得できます。UV が範囲外でもタイリングの可能性があります。Vulkan の `ATTRIBUTE` には確認済みのセマンティクスだけを割り当てます。
- `xxmi_diff_cb` の `before` と `after` にそれぞれ `capture`、`draw`、必要に応じて `vs-cb0` などのスロットを指定します。`baseline`、`repeat`、`restored` で再現性を確認します。行列の候補は推定値です。
- `xxmi_inspect_shader` にステージと描画 ID または16桁のハッシュを指定します。シグネチャとリソース宣言を記録するにはシェーダー生成前に `[Hunting] capture_shader_fingerprints=1` を設定します。
- `xxmi_trace_override` は分岐結果と実行順序を表示します。`view="binding_history"` でスロットの履歴を調べます。`compare` に別のキャプチャと描画を指定すると最初の差分を確認できます。要求されたバインドと実際に観測されたバインドを区別します。
- 更新前に `xxmi_match_broken_hashes` の `action="save_baseline"` で基準データを保存します。再起動後、`action="match"` に保存した `baseline` と新しい `capture` を指定します。画面外のリソースは記録されない場合があるため、INI の編集前に候補の根拠を確認します。
- `xxmi_trigger_binding` に現在の `binding_id` と一意の16進数の `operation_id` を指定します。切り替えには `press`、順送りと逆送りには `next` と `previous`、長押しには `hold` と `hold_ms`（1～5000ミリ秒）を指定します。同じセッションで `release` を使うと、指定時間が経過する前に解除できます。INI コマンドが実行され、トグルロックが適用されます。
- 読み取り・制御・画面の権限で `xxmi_sweep_variants` を使うと、番号付きの PNG 比較シートが生成されます。表示順に `targets` を指定します。既定の `trial` は変数のみを変更します。`binding` は INI コマンドを実行するため、他の効果が残る場合があります。`restored` と `stop_reason` を確認します。
- GPU デバイスを喪失した後は、切断後でも読み取りと分析の権限で `xxmi_get_gpu_fault` にインポーターキーを指定して照会できます。`action="list"` は保存された記録を表示します。復旧した停止や描画候補だけでは原因を特定できません。

### フレーム時間の比較

プロファイリングを許可し、`xxmi_start_profile` にセッション、`warmup=60`、`frames=600` を指定します。一時変数の検証には trial ID も指定します。返された ID で `xxmi_get_profile` を呼び出します。`view=spikes` は `spike_ms` を超えた区間、`frames` は全標本、`metrics` は項目別の負荷を示します。`xxmi_finish_profile` の `stop` で終了し、`cancel` で取り消します。同じ条件で繰り返し、`xxmi_compare_profiles` で標準偏差、標本数、設定も確認します。

Present 間隔を ms で測定します。FPS は 1000 を平均間隔で割った値です。パーセンタイルは順位を切り上げます。1% Low は遅い方から 1%（個数は切り上げ）の平均間隔で 1000 を割ります。標準偏差は母集団基準です。`thread_cpu` は単一の Present スレッドの平均 CPU 時間を推定します。`detail` は負荷が増えます。CPU 区間は待機を含み、重複する場合があります。GPU 時間は測定できた D3D11 フレーム処理または D3D12 と Vulkan のキューに限ります。欠測値は不明です。詳細測定は最大 8 回の追加 Present で GPU 結果を待ちます。シーン変更前に要約を取得します。

### 条件付き収集とスナップショットの比較

`xxmi_collect` に接続中のセッションと保存項目を指定します。`when` を省略すると直ちに収集します。変数の変更を待つ例ではセッションと変数名を実際の値に置き換えます。

```json
{
  "session": "SESSION",
  "when": { "kind": "variable", "name": "$toggle", "value": 1 },
  "wait_ms": 15000,
  "variables": ["$toggle"],
  "active_mods": true,
  "diagnostics": true,
  "screen": true
}
```

- `active_mod` は直近 60 フレームで有効な INI のパスを `name` と照合します。`diagnostic` は `name` で文字列、`level` で重大度を指定します。`new_only` が真なら変更後から確認します。短時間の有効化は定期確認で見逃す場合があります。
- `draw` では `when.draw` に検索条件、`analysis` にセッションを含む `xxmi_start_analysis` の引数を指定します。選択したリソースを検索区間全体で保存し、記録したバインドをテクスチャハッシュで絞り込みます。`frame_time` では `profile` に `session`、`frames`、`spike_ms` を指定します。どちらも区間終了後に最初の一致を使います。区間は `wait_ms`（最大 40000）より短くします。タイムアウトでキャンセルを要求します。返されたジョブは終了まで確認します。
- 他の収集処理は一致後に始まります。条件の発生、キャプチャ開始、相対フレーム、画面取得の時刻は異なる場合があります。過去の画面は復元できません。部分収集では `issues` とジョブの詳細を確認します。バインドが欠けると判定できない場合があります。GPU 読み戻しで描画が遅れることがあります。ファイルはバックグラウンドで保存します。

`xxmi_get_snapshot` に `state.snapshot` と `image=true` を指定して PNG を取得します。接続中の最新 12 件を最大 15 分間保持します。許可されたエディターで修正し、再読み込み後に同じ項目を収集します。`xxmi_compare_snapshots` に両方の ID を指定すると変数、有効な INI、診断、画素を比較できます。`region` は保存画像のピクセル座標です。`xxmi_compare_draws` にはキャプチャ ID と描画 ID の組を 2 つ指定して呼び出しとスロットを比較します。検証後に一時変数と Hunting を復元します。
