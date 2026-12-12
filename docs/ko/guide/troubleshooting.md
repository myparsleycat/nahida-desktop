# 문제 해결

## 게임 등록 시 임포터 선택 불가

[XXMI](../others/set-up-xxmi)에서 선택한 런처를 확인합니다. 내장 런처는 게임 폴더를 지정하고 임포터 패키지를 설치해야 합니다. 설치 후 [게임 설정](../features/mod-manager/games)에서 해당 임포터를 선택합니다.

## 모드 동시 활성화 시 충돌

기준 모드를 활성화하고 [충돌 모드 찾기](../features/mod-manager/mod-tools#find-conflict)를 실행합니다. 다른 모드가 절반씩 비활성화될 때마다 게임에서 충돌이 재현되는지 확인합니다. 게임 업데이트 이후 발생한 오류는 [게임별 수정 도구](../features/mod-manager/mod-tools#fix)의 지원 범위를 확인합니다.

## 모델 텍스처 누락 또는 모션 재생 실패

[캐릭터 지정](../features/mod-manager/character-data)이 올바른지 확인합니다. 캐릭터 모션을 재생하려면 해당 캐릭터의 모션 데이터와 모드 메시의 본 가중치가 필요합니다. 일부 부위에 게임 원본 텍스처가 보이면 뷰어의 [텍스처 선택](../features/mod-manager/model-viewer#texture-choice)을 확인합니다.

## 게임 내 알림만 표시되고 오버레이 패널이 열리지 않는 경우

[게임 내 오버레이](../features/game-overlay) 설정에서 모드 매니저를 켭니다. 게임 창을 선택하고 설정한 단축키를 누릅니다. 기본값은 `Ctrl+Shift+F12`입니다.

## 업로드 진행률 0% 유지

[전송 상태](../features/transfers)가 `기존 파일 확인 중`이면 서버가 재사용 가능한 파일을 확인하고 있습니다. 전체 항목 수가 확정되면 처리 건수와 전체 건수가 표시됩니다.

## 문제 신고

[설정 → 문제 신고](../features/settings#report-a-problem)에 게임 이름, 재현 순서, 예상한 결과와 실제 결과를 적습니다. 필요한 경우 화면 캡처나 로그를 첨부합니다.
