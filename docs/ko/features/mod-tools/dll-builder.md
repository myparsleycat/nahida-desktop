# 4001 Fixer

원신의 `4001` 오류(불법 프로그램 감지)는 XXMI에 포함된 기본 DLL 대신 `XXMI-Libs-Package` 소스에서 빌드한 DLL을 사용하면 해결되는 경우가 많습니다.

`4001 Fixer`는 교체용 `d3d11.dll`을 빌드하거나 기존 DLL에 PE 패딩 다양화를 적용합니다.

## 필수 빌드 도구 설치

빌드 도구는 직접 설치해야 하지만 Git은 앱이 첫 빌드 시 자동으로 준비하므로 따로 설치할 필요가 없습니다.

1. [Visual Studio 2026 Build Tools](https://aka.ms/vs/stable/vs_buildtools.exe)를 내려받아 실행합니다.
2. **C++를 사용한 데스크톱 개발**을 선택한 뒤 **개별 구성 요소**에서 최신 **MSVC x64/x86 빌드 도구**와 **Windows 11 SDK**를 포함해 설치하세요.

선택한 라이브러리 버전에 따라 `Python 3`이나 `CMake`가 추가로 필요할 수 있고, 구버전은 **MSVC v143 - VS 2022 C++ x64/x86 빌드 도구**(또는 [Visual Studio 2022 Build Tools](https://aka.ms/vs/17/release/vs_BuildTools.exe))가 필요합니다. 빌드를 시작하면 앱이 필요한 도구가 설치되어 있는지 먼저 확인하고 부족한 항목을 안내합니다.

## XXMI 연결하기

4001 Fixer를 사용하려면 먼저 [XXMI 설정](/ko/others/set-up-xxmi)을 마쳐야 합니다.

## DLL 빌드

빌드 화면에는 다음 옵션이 있습니다.

- **제공자**: 빌드할 `XXMI-Libs-Package` 저장소를 고릅니다(`myparsleycat`은 `XXMI-Libs-Package-Forked` 포크를 빌드합니다).
- **버전**: 빌드할 XXMI 라이브러리 버전을 고릅니다.
- **대상 GIMI 임포터**: 빌드한 DLL을 적용할 GIMI Importer를 선택하며, `4001` 오류는 원신에서만 발생하므로 GIMI Importer만 표시됩니다.

**빌드 시작**을 누르면 빌드가 진행됩니다. 필요한 도구나 SDK를 찾지 못해 실패하면 화면에 표시되는 안내에 따라 설치·복구하거나 **Visual Studio 경로**를 직접 지정하세요.

## DLL 패딩 다양화

**DLL 패딩 다양화** 탭은 선택한 GIMI Importer의 `d3d11.dll` 동작은 바꾸지 않고 파일만 변형해 적용합니다. 적용 전 원본 파일을 자동으로 백업하므로 언제든 복원할 수 있습니다.

## 시스템 폴더와 관리자 권한

GIMI Importer가 `C:\Program Files\`처럼 보호된 위치에 있으면 DLL을 설치할 때 Windows UAC 프롬프트가 뜨며, 거부하면 작업이 실패합니다. 게임이 `d3d11.dll`을 사용 중이면 파일을 교체할 수 없으므로 먼저 게임을 종료하세요.

## 안전하지 않은 모드

XXMI는 **안전하지 않은 모드**가 꺼져 있으면 공식 DLL이 아닐 때 경고를 띄우지만, 4001 Fixer로 DLL을 적용하면 GIMI Importer의 해당 옵션이 자동으로 켜집니다. 그래도 `d3d11.dll` 서명이 유효하지 않다는 경고가 표시되면 아래 경로에서 직접 켜 주세요.

- **내장 런처**: XXMI 페이지에서 GIMI Importer를 열고 `고급` 탭에서 `안전하지 않은 모드`를 켭니다.
- **XXMI 런처**: XXMI 런처 설정에서 안전하지 않은 모드를 켭니다.

설정을 바꾼 뒤 게임을 다시 실행하세요. 내장 런처에서 서명된 공식 DLL로 되돌리려면 Importer의 `패키지` 탭에서 `공식 DLL로 복원`을 클릭합니다.
