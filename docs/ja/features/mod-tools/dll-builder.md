# 4001 Fixer

原神の `4001` エラー（不正プログラムの検出）は、XXMI に同梱されている標準の DLL の代わりに `XXMI-Libs-Package` のソースからビルドした DLL を使うと解消される場合が多くあります。

`4001 Fixer` は、代替の `d3d11.dll` をビルドするか、既存の DLL に PE パディングの多様化を適用します。

## 必要なビルドツールをインストール

ビルドツールは手動でインストールする必要があります。Git を別途インストールする必要はありません。Nahida Desktop が初回ビルド時にポータブル版 Git（MinGit、約 40MB）をダウンロードし、アプリデータフォルダー内で使用します。

1. [Visual Studio 2026 Build Tools](https://aka.ms/vs/stable/vs_buildtools.exe) をダウンロードして実行します。
2. **C++ によるデスクトップ開発**を選択します。**個別のコンポーネント**で最新の **MSVC x64/x86 ビルドツール**と **Windows 11 SDK (10.0.26100)** を含めてインストールします。

動作要件を確認した `myparsleycat` の `v1.3.4-nhd.34` から `v3.0.1` までは、Visual Studio 2026 18.12 以降、MSVC 14.52 以降、Windows SDK `10.0.26100.0` が必要です。[ビルド要件](https://github.com/myparsleycat/XXMI-Libs-Package-Forked/blob/v3.0.1/README.md)

- `v1.3.4-nhd.41` から `v3.0.1` までは、シェーダーのヘッダーを生成するために、Python 3 (`python`) を `PATH` から実行できるようにします。[シェーダーのビルド設定](https://github.com/myparsleycat/XXMI-Libs-Package-Forked/blob/v1.3.4-nhd.41/DirectX11/DirectX11.vcxproj)
- `v2.0.1` から `v3.0.1` までは、SafetyHook をビルドするために、CMake 3.28 以降 (`cmake`) も `PATH` から実行できるようにします。[SafetyHook のビルド設定](https://github.com/myparsleycat/XXMI-Libs-Package-Forked/blob/v2.0.1/ThirdPartyLibs/SafetyHook/CMakeLists.txt)

### MSVC v143 を使用するバージョン

SpectrumQT の `v1.4.6` までと、確認済みの `myparsleycat` の `v1.2.2-nhd.10` から `v1.3.3-nhd.33` までは `v143` を使用します。Visual Studio 2026 Build Tools の**個別のコンポーネント**で **MSVC v143 - VS 2022 C++ x64/x86 ビルドツール**を追加します。[Visual Studio 2022 Build Tools](https://aka.ms/vs/17/release/vs_BuildTools.exe) に `v143` と Windows 10 または 11 の SDK をインストールして使用することもできます。

## XXMI を設定

この機能を使うには、先に XXMI を設定する必要があります。詳しくは [XXMI の設定](/ja/others/set-up-xxmi) を参照してください。

## DLL をビルド

ビルド画面には次のオプションがあります。

- **プロバイダー**: ビルドする `XXMI-Libs-Package` リポジトリを選択します。`myparsleycat` は `XXMI-Libs-Package-Forked` フォークをビルドします。
- **バージョン**: ビルドする XXMI ライブラリのバージョンを選択します。
- **対象 GIMI Importer**: ビルドした DLL を適用する GIMI Importer を選択します。`4001` エラーは原神でのみ発生するため、GIMI Importer のみが表示されます。

**ビルド開始** ボタンをクリックするとビルドが始まります。Windows SDK のヘッダー（`crtdbg.h` など）や必要な SDK バージョンが見つからずにビルドが失敗した場合は、インストールまたは修復の案内が表示されます。SDK がインストール済みの場合は、Visual Studio Installer で該当するインストールを修復するか、**Visual Studio のパス** に、必要なツールセットと SDK を含む Visual Studio または Build Tools のインストールフォルダーか `vcvars64.bat` を指定してください。

要件が確認されているバージョンでは、ソースをダウンロードする前に Visual Studio の互換性を確認します。保存したパスに互換性がない場合は、保存したパスを消去して自動検索を使うか、互換性のあるインストール先を保存してください。

## DLL パディング多様化

**DLL パディング多様化** タブは、選択した GIMI Importer の `d3d11.dll` のレイアウトを変えずに、PE パディングのバイトを多様化します。適用前に同じフォルダーに `pepd` バックアップファイルを作成し、多様化した DLL が適用されている間は復元の操作を表示します。

## システムフォルダーと管理者権限

GIMI Importer が `C:\Program Files\` などの保護された場所にある場合、DLL のインストール時に Windows の UAC プロンプトが表示されます。プロンプトを拒否すると操作は失敗します。ゲームが `d3d11.dll` を使用中の場合はファイルを置き換えられないため、先にゲームを終了してください。

## 安全でないモード

**安全でないモード** がオフの場合、XXMI は公式提供ではない DLL に対して警告を表示します。4001 Fixer で DLL を適用すると、GIMI Importer の安全でないモードが自動的にオンになります。それでも `d3d11.dll` の署名が無効であるという警告が表示される場合は、手動でオンにしてください。

- **内蔵ランチャー**: XXMI ページで GIMI Importer を開き、`詳細設定` タブで `安全でないモード` をオンにします。
- **XXMI Launcher**: XXMI Launcher の設定で Unsafe Mode をオンにします。

その後、ゲームを再起動します。内蔵ランチャーで署名済みの DLL に戻すには、Importer の `パッケージ` タブで `公式 DLL に戻す` をクリックします。
