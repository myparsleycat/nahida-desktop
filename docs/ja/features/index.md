# 機能

左側のナビゲーションレールから開ける各画面を説明します。

## 転送 {#transfers}

ダウンロードとアップロードの状態を表示します。転送の一時停止、再開、再試行ができます。同時実行数とダウンロード帯域幅の制限は、[設定 → 転送](/ja/features/settings#transfer) で設定します。

アップロード時の `既存ファイルを確認中` はサーバー上のファイルを照合する段階です。総数が確定すると、スピナーから処理済み件数の表示に切り替わります。

## [GameBanana](/ja/features/gamebanana)

Web ブラウザを開かずに GameBanana の MOD を閲覧してダウンロードできます。ログインは任意で、いいねなどアカウントが必要な操作でのみ必要です。

## [MODマネージャー](/ja/features/mod-manager/)

登録したゲームごとに、MOD の有効化、無効化、整理、[プレビュー](/ja/features/mod-manager/previews) を行います。[プリセットとトグルプリセット](/ja/features/mod-manager/presets) の管理や、選択した MOD に対する [MOD ツール](/ja/features/mod-manager/mod-tools) の起動もここから行えます。MOD ツールには [モデルビューアー](/ja/features/mod-manager/model-viewer) などがあります。

ゲーム中に MOD を切り替えるには [ゲーム内オーバーレイ](./game-overlay) を使います。

## Tools

ツール画面から次の機能を開けます。

- [ライブ壁紙](./live-wallpaper)
- [4001 Fixer](/ja/features/mod-tools/dll-builder)
- [トグルの永続保存](/ja/features/mod-tools/persist-toggles)
- XXMI メニューメーカー
- Toggle Viewer ジェネレーター
- Fix Tool Manager
- 二分探索
- 体型変更 (ベータ)
- タッチプロファイル (ベータ)
- [Blender ライブプレビュー (ベータ)](/ja/features/mod-manager/blender-live-preview)

モデルビューアー、テクスチャ リサイザー、Vulkan アウトライン補正、液体噴射ポイント、競合する MOD を探すなど、1 つの MOD を対象とする [MOD ツール](/ja/features/mod-manager/mod-tools) は、MODマネージャーで MOD のコンテキストメニューから開きます。

## Nahida Agent

MOD を扱うアプリ内アシスタントです。[設定 → Nahida Agent](/ja/features/settings#nahida-agent) でプロバイダーとモデルを設定すると、ナビゲーションレールに表示されます。

## [XXMI](/ja/others/set-up-xxmi)

ゲームを内蔵ランチャーとインストール済みの XXMI Launcher のどちらで起動するかを選択し、Importer パッケージ、XXMI ライブラリ、ReShade、ゲームごとの設定を管理します。

## ドライブ、共有ドライブ、バックアップ {#drive}

Nahida Drive へのファイルのアップロードと Nahida Drive からのダウンロード、共有ドライブのリンクを自分のドライブへ取り込む操作、MOD フォルダーの定期バックアップを行います。これらの画面は nahida.live アカウントでログインすると表示されます。

共有ドライブで共有リンクを入力し、必要に応じてパスワードを入力して取り込むフォルダーを選びます。

バックアップではゲームの MOD フォルダーや追加のフォルダーを選び、スケジュールか変更検知を設定します。復元時は履歴から対象のフォルダーを選び、空のフォルダーを復元先に指定します。

## [設定](/ja/features/settings)

アプリの動作、更新、ドライブ、転送、ネットワークプロキシ、GitHub トークン、Nahida Agent、問題の報告を設定します。MODマネージャーの設定は [MOD 設定](/ja/features/mod-manager/settings) にあります。
