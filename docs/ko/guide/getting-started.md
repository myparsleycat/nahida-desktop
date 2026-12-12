# 시작하기

## GitHub Release에서 다운로드

최신 버전은 다음 두 가지 Windows amd64 실행 파일로 배포됩니다.

- [**nahida-desktop-windows-amd64-installer.exe**](https://github.com/myparsleycat/nahida-desktop/releases/latest/download/nahida-desktop-windows-amd64-installer.exe): 인스톨러 버전
- [**nahida-desktop-windows-amd64.exe**](https://github.com/myparsleycat/nahida-desktop/releases/latest/download/nahida-desktop-windows-amd64.exe): 설치 없이 실행하는 포터블 버전

릴리스 노트와 기타 파일은 [GitHub Releases](https://github.com/myparsleycat/nahida-desktop/releases/latest) 페이지에 있습니다.

릴리스 페이지의 `SHA256SUMS`에는 두 파일의 체크섬이 있습니다. 나히다 데스크탑은 64비트 Windows에서만 실행됩니다. 게임바나나 로그인에는 Microsoft Edge WebView2 런타임이 필요합니다. 인스톨러는 이를 함께 설치하며, 포터블 버전은 미리 설치되어 있어야 합니다.

## 첫 모드 적용하기

1. XXMI 게임은 [XXMI 연결하기](../others/set-up-xxmi)에 따라 게임 폴더를 지정하고 임포터 패키지를 설치합니다. 이환이나 폴더만 관리할 경우에는 2단계부터 진행합니다.
2. [모드 매니저](../features/mod-manager/games)의 게임 선택기에서 `게임 추가`를 선택합니다. 설치한 임포터를 선택합니다. 이환은 `NTE`와 설치 폴더를, 폴더만 관리할 때는 `없음`과 모드 폴더를 선택합니다.
3. 사이드바에서 모드를 넣을 폴더를 선택하고 모드 폴더나 압축 파일을 목록으로 끌어다 놓습니다. [게임바나나](../features/gamebanana)에서 다운로드할 때는 저장 대상으로 모드 매니저를 선택합니다.
4. 목록에서 모드가 비활성 상태라면 클릭해 활성화합니다. `게임 실행`을 누르고 게임에서 변경 사항을 확인합니다. 임포터가 `없음`이면 게임은 별도로 실행합니다.

게임을 실행하지 않고 모델을 확인하려면 모드를 우클릭하고 [도구 → 모델 뷰어](../features/mod-manager/model-viewer)를 선택합니다.

## 직접 빌드하기

빌드에는 다음 도구가 필요합니다.

- Go (`go.mod`에 지정된 버전)
- Task v3
- Rustup, Visual Studio C++ Build Tools, Windows SDK (amd64)

```sh
git clone https://github.com/myparsleycat/nahida-desktop.git
cd nahida-desktop
go install github.com/go-task/task/v3/cmd/task@v3.53.1
task build
```

`task build`는 Windows 실행 파일을 `bin/nahida-desktop.exe`에 생성합니다.
