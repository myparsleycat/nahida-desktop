import { defineConfig, type DefaultTheme } from "vitepress";

const docsBasePath = process.env.DOCS_BASE_PATH || "/";

function navigation(lang: "en" | "ko" | "ja" | "zh-CN"): DefaultTheme.Config {
    const prefix = lang === "en" ? "" : "/" + lang;
    const label = (en: string, ko: string, ja: string, zh: string) => ({ en, ko, ja, "zh-CN": zh })[lang];
    const page = (text: string, path: string) => ({ text, link: prefix + path });
    const section = (path: string, text: string, anchor: string) =>
        page(text, path + "#" + encodeURIComponent(anchor.normalize("NFD")));

    const start = page(label("Getting started", "시작하기", "はじめに", "快速开始"), "/guide/getting-started");
    const features = page(label("Features", "상세 기능", "機能一覧", "功能一览"), "/features/index");
    const help = page(label("Troubleshooting", "문제 해결", "トラブルシューティング", "故障排查"), "/guide/troubleshooting");
    const mods = "/features/mod-manager/";
    const xxmi = "/others/set-up-xxmi";
    const viewer = mods + "model-viewer";
    const wallpaper = "/features/live-wallpaper";
    const tools = mods + "mod-tools";
    const settings = "/features/settings";

    return {
        nav: [
            page(label("Home", "홈", "ホーム", "首页"), "/"),
            start,
            features,
            help,
            { text: label("Nahida Live", "나히다 라이브", "ナヒーダライブ", "纳西妲直播"), link: "https://nahida.live" },
        ],
        sidebar: [
            {
                text: label("Introduction", "시작 안내", "入門", "入门"),
                items: [
                    page(label("About Nahida Desktop", "나히다 데스크탑 소개", "Nahida Desktop とは", "关于 Nahida Desktop"), "/guide/what-is-nahida-desktop"),
                    start,
                    features,
                ],
            },
            {
                ...page(label("Mod Manager", "모드 매니저", "MOD マネージャー", "模组管理器"), mods + "index"),
                collapsed: true,
                items: [
                    page(label("Manage games", "게임 관리", "ゲーム管理", "游戏管理"), mods + "games"),
                    section(mods + "index", label("Add mods", "모드 추가", "MOD を追加", "添加模组"),
                        label("add-mods", "모드-추가", "mod-を追加", "添加模组")),
                    section(mods + "index", label("Group by", "폴더 분류", "フォルダーの分類", "文件夹分组"), "group-by"),
                    section(mods + "index", label("Search", "검색", "検索", "搜索"), "search"),
                    section(mods + "index", label("Key bindings", "단축키 변경", "キー設定", "快捷键"), "keys"),
                    page(label("Previews", "미리보기", "プレビュー", "预览"), mods + "previews"),
                    page(label("Presets", "프리셋", "プリセット", "预设"), mods + "presets"),
                    section(mods + "presets", label("Toggle presets", "토글 프리셋", "トグルプリセット", "切换状态预设"), "toggle-presets"),
                    page(label("Mod settings", "모드 설정", "MOD 設定", "模组设置"), mods + "settings"),
                    section(mods + "settings", label("Compression", "모드 압축", "MOD 圧縮", "模组压缩"),
                        label("mod-compression", "모드-압축", "mod圧縮", "模组压缩")),
                    page(label("In-game overlay", "게임 내 오버레이", "ゲーム内オーバーレイ", "游戏内覆盖层"), "/features/game-overlay"),
                ],
            },
            {
                ...page("XXMI", xxmi),
                collapsed: true,
                items: [
                    section(xxmi, label("Built-in launcher", "내장 런처", "内蔵ランチャー", "内置启动器"),
                        label("built-in-launcher", "내장-런처", "内蔵ランチャー", "内置启动器")),
                    page(label("Importer settings", "임포터 설정", "インポーター設定", "导入器设置"), "/others/xxmi-importers"),
                    section(xxmi, label("XXMI Launcher", "XXMI 런처", "XXMI Launcher", "XXMI Launcher"),
                        label("xxmi-launcher", "xxmi-런처", "xxmi-launcher", "xxmi-launcher")),
                    section(xxmi, label("Pre-launch checks", "실행 전 검사", "起動前の確認", "启动前检查"),
                        label("pre-launch-checks", "실행-전-검사", "起動前の確認", "启动前检查")),
                ],
            },
            {
                ...page(label("Model Viewer", "모델 뷰어", "モデルビューアー", "模型查看器"), viewer),
                collapsed: true,
                items: [
                    section(viewer, label("Controls", "조작", "操作", "操作"), label("controls", "조작", "操作", "操作")),
                    section(viewer, label("Toon style", "툰 스타일", "トゥーンスタイル", "卡通风格"), "toon-style"),
                    section(viewer, label("Texture source", "텍스처 선택", "テクスチャ選択", "纹理选择"), "texture-choice"),
                    page(label("Character data", "캐릭터 데이터", "キャラクターデータ", "角色数据"), mods + "character-data"),
                    section(viewer, label("Playback", "재생 컨트롤러", "再生コントローラー", "播放控制器"), "playback"),
                    section(viewer, label("Game link", "게임 연동", "ゲーム連携", "游戏联动"),
                        label("game-link", "게임-연동", "ゲーム連携", "游戏联动")),
                    page(label("Blender live preview", "Blender 실시간 미리보기", "Blender ライブプレビュー", "Blender 实时预览"), mods + "blender-live-preview"),
                ],
            },
            {
                ...page(label("Live wallpaper", "라이브 배경화면", "ライブ壁紙", "动态壁纸"), wallpaper),
                collapsed: true,
                items: [
                    section(wallpaper, label("Create a scene", "첫 씬 만들기", "シーンを作成する", "创建场景"),
                        label("create-a-scene", "첫-씬-만들기", "シーンを作成する", "创建场景")),
                    section(wallpaper, label("Camera sequence", "카메라 이동", "カメラの移動", "相机移动"),
                        label("animate-the-camera", "카메라-이동-만들기", "カメラを移動させる", "设置相机移动")),
                    section(wallpaper, label("Monitors and scene files", "모니터와 씬 파일", "モニターとシーンファイル", "显示器和场景文件"),
                        label("manage-monitors-and-scene-files", "모니터와-씬-파일-관리", "モニターとシーンファイルの管理", "管理显示器和场景文件")),
                ],
            },
            {
                ...page(label("Mod tools", "모드 도구", "MOD ツール", "模组工具"), tools),
                collapsed: true,
                items: [
                    section(tools, label("Animation conversion", "애니메이션 변환", "アニメーション変換", "动画转换"), "animation"),
                    section(tools, label("Merge mods", "모드 병합", "MOD の結合", "合并模组"), "merge"),
                    section(tools, label("Find conflicts", "충돌 모드 찾기", "競合の検出", "查找冲突"), "find-conflict"),
                    section(tools, label("Fix and roll back", "모드 수정 및 롤백", "修正とロールバック", "修复和回滚"), "fix"),
                    page("4001 Fixer", "/features/mod-tools/dll-builder"),
                    page(label("Persist toggles", "토글 영구 저장", "トグルの永続保存", "持久保存切换状态"), "/features/mod-tools/persist-toggles"),
                ],
            },
            {
                text: label("Downloads and storage", "다운로드와 저장 공간", "ダウンロードとストレージ", "下载与存储"),
                items: [
                    page(label("GameBanana", "게임바나나", "GameBanana", "GameBanana"), "/features/gamebanana"),
                    page(label("Drive", "드라이브", "ドライブ", "网盘"), "/features/drive"),
                    page(label("Shared Drive", "공유 드라이브", "共有ドライブ", "共享网盘"), "/features/shared-drive"),
                    page(label("Backup and restore", "백업 및 복원", "バックアップと復元", "备份与恢复"), "/features/backup"),
                    page(label("Transfers", "전송", "転送", "传输"), "/features/transfers"),
                ],
            },
            {
                text: label("Settings and support", "설정 및 도움말", "設定とサポート", "设置与帮助"),
                items: [
                    page(label("Settings", "설정", "設定", "设置"), settings),
                    page(label("Nahida Agent", "나히다 에이전트", "Nahida Agent", "Nahida Agent"), "/features/agent"),
                    help,
                    section(settings, label("Report a problem", "문제 신고", "問題を報告", "反馈问题"), "report-a-problem"),
                ],
            },
        ],
        outline: { level: [2, 3], label: label("On this page", "이 페이지에서", "このページの内容", "本页目录") },
        docFooter: {
            prev: label("Previous page", "이전 페이지", "前のページ", "上一页"),
            next: label("Next page", "다음 페이지", "次のページ", "下一页"),
        },
        sidebarMenuLabel: label("Menu", "메뉴", "メニュー", "菜单"),
        returnToTopLabel: label("Back to top", "맨 위로", "トップに戻る", "返回顶部"),
    };
}

export default defineConfig({
    base: docsBasePath,
    title: "Nahida Desktop Docs",
    description: "Nahida Desktop",
    themeConfig: {
        ...navigation("en"),
        footer: {
            message:
                "Nahida is a character from Genshin Impact, and the copyright for this character belongs to HoYoverse.",
        },
        socialLinks: [{ icon: "github", link: "https://github.com/myparsleycat/nahida-desktop" }],
        search: {
            provider: "local",
        },
        editLink: {
            pattern: "https://github.com/myparsleycat/nahida-desktop/edit/main/docs/:path",
        },
    },
    locales: {
        root: {
            label: "English",
            lang: "en",
            title: "Nahida Desktop",
            description: "A Mod Manager",
        },
        ko: {
            label: "한국어",
            lang: "ko",
            link: "/ko/",
            title: "Nahida Desktop",
            description: "모드 매니저",
            themeConfig: navigation("ko"),
        },
        ja: {
            label: "日本語",
            lang: "ja",
            link: "/ja/",
            title: "Nahida Desktop",
            description: "MODマネージャー",
            themeConfig: navigation("ja"),
        },
        "zh-CN": {
            label: "简体中文",
            lang: "zh-CN",
            link: "/zh-CN/",
            title: "Nahida Desktop",
            description: "模组管理器",
            themeConfig: navigation("zh-CN"),
        },
    },
    lastUpdated: true,
});
