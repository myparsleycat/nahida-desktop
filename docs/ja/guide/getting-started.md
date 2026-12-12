# はじめに

## GitHub Releases からダウンロード

最新バージョンは、次の 2 種類の Windows amd64 実行ファイルとして配布されています。

- [**nahida-desktop-windows-amd64-installer.exe**](https://github.com/myparsleycat/nahida-desktop/releases/latest/download/nahida-desktop-windows-amd64-installer.exe): インストーラー版
- [**nahida-desktop-windows-amd64.exe**](https://github.com/myparsleycat/nahida-desktop/releases/latest/download/nahida-desktop-windows-amd64.exe): インストールせずに実行できるポータブル版

リリースノートとその他のファイルは [GitHub Releases](https://github.com/myparsleycat/nahida-desktop/releases/latest) ページにあります。

リリースページの `SHA256SUMS` には、両方のファイルのチェックサムが記載されています。Nahida Desktop は 64 ビット版 Windows でのみ動作します。GameBanana へのサインインには Microsoft Edge WebView2 Runtime を使用します。インストーラー版は自動的にインストールしますが、ポータブル版ではあらかじめインストールされている必要があります。

## 最初の MOD を適用する

1. XXMI 対応ゲームは [XXMI の設定](../others/set-up-xxmi)でゲームフォルダーを指定し、インポーターのパッケージをインストールします。異環やフォルダー管理のみの場合は手順 2 から始めます。
2. [MOD マネージャー](../features/mod-manager/games) のゲーム選択メニューで `ゲーム追加` を選び、インストールしたインポーターを選びます。異環では `NTE` とインストールフォルダー、管理のみの場合は `なし` と MOD フォルダーを選びます。
3. サイドバーで保存先を選び、MOD フォルダーか圧縮ファイルを一覧にドロップします。[GameBanana](../features/gamebanana) からダウンロードする場合は保存先に MOD マネージャーを選びます。
4. 無効な MOD はクリックして有効にします。ゲームを起動して反映を確認します。`なし` を選んだ場合はゲームを別途起動します。

ゲームを起動せずにモデルを確認するには、MOD を右クリックして [ツール → モデルビューアー](../features/mod-manager/model-viewer)を選びます。

## ソースからビルド

ビルドには次のツールが必要です。

- Go（`go.mod` に指定されたバージョン）
- Task v3
- Rustup, Visual Studio C++ Build Tools, Windows SDK (amd64)

```sh
git clone https://github.com/myparsleycat/nahida-desktop.git
cd nahida-desktop
go install github.com/go-task/task/v3/cmd/task@v3.53.1
task build
```

`task build` は Windows 実行ファイルを `bin/nahida-desktop.exe` に作成します。
