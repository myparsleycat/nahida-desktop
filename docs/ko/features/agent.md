# 나히다 에이전트

## 모델 연결

1. [설정 → 나히다 에이전트](./settings#nahida-agent)에서 공급자를 지정하고 모델을 선택하거나 모델 ID를 입력합니다.
2. 공급자에 따라 API 키를 입력하거나 ChatGPT 계정으로 로그인합니다. Claude 구독은 아래 절차로 연결하며, 사용자 지정 공급자는 프로토콜과 엔드포인트, 이미지 입력 지원 여부를 함께 설정합니다.
3. **연결 테스트**로 응답을 확인한 뒤 **저장**을 누르면 내비게이션 레일에 나히다 에이전트가 표시됩니다.

### Claude 구독

**공급자**에서 **Claude**를 선택한 다음 **Claude로 로그인**을 누릅니다. 브라우저에서 구독 계정으로 로그인한 뒤 모델을 선택하고 **연결 테스트**와 **저장**을 차례로 누릅니다. 연결 테스트와 대화는 구독 사용량에 포함되며, **Anthropic** 공급자는 API 키를 사용합니다.

## 대화의 작업 범위

| 실행 경로 | 작업 범위 |
|---|---|
| [모드 매니저](./mod-manager/) → 모드 우클릭 → **도구 → 나히다 에이전트** | 선택한 모드의 폴더 |
| 내비게이션 레일 → **나히다 에이전트** | 모든 게임의 Mods 폴더 |

현재 작업 범위는 입력창 하단에 표시되며, **새 대화**를 열어도 기존 범위는 그대로 유지됩니다.

### 모드 분석 요청 예시

> 이 모드의 INI 파일에서 토글 키 목록을 추출해 각 키의 파일명과 섹션명을 표로 정리해 주세요. 원본 파일은 수정하지 마세요.

이미지 입력을 지원하는 모델에는 메시지당 최대 4장, 각 5MB 이하의 이미지를 첨부할 수 있습니다. 첨부한 이미지는 모델 공급자에게 전송되므로 개인정보는 미리 지우세요.

## 작업 승인과 파일 복원

파일을 수정하기 전에 먼저 [백업](./backup)을 생성해 두세요. 승인 요청이 뜨면 대상과 작업 내용을 확인한 뒤 **한 번 승인** 또는 **거절**을 선택합니다. Python과 PowerShell 스크립트는 Windows 계정 권한으로 실행되어 모드 폴더 밖의 파일에도 접근할 수 있으며, 활성화한 MCP 도구는 자동으로 실행됩니다.

**이 지점으로 되돌리기**는 대화 기록에만 적용되므로 **수정한 파일은 복원되지 않습니다.**

## 학습 데이터 제공

선택 항목인 **학습 데이터로 제공**에 동의하면 대화 내용과 모델 추론, 도구 입력·결과, 이미지, 대화 기본 정보가 Nahida 서버로 전송됩니다.

## 에이전트에서 XXMI 연결

### 에이전트 연동

**설정 → 나히다 에이전트 → XXMI 에이전트 연동**에서 나히다 에이전트, Codex, Claude Code 또는 Antigravity를 선택합니다. 외부 클라이언트는 사용자 전체 또는 프로젝트 폴더에 설치할 수 있습니다. 표시된 경로를 확인하고 XXMI MCP, 권한과 스킬을 선택한 후 **적용**을 누릅니다. Desktop을 실행한 상태에서 외부 클라이언트를 다시 시작하고 필요한 경우 프로젝트 설정을 승인합니다. **연결 테스트**는 Desktop의 MCP 응답을 확인하며 **상태 새로고침**으로 실제 연결 수를 확인합니다.

[Antigravity](https://antigravity.google/docs/mcp/)의 `mcp_config.json` 파일과 `skills` 폴더는 사용자 전체에 적용할 때는 `~/.gemini/config/`에, 프로젝트에 적용할 때는 해당 프로젝트의 `.agents/`에 저장됩니다. Codex와 Antigravity는 프로젝트의 `.agents/skills/`를 공유하므로 Codex 연동에서 이미 XXMI 스킬을 관리하는 경우 Antigravity에서는 XXMI MCP만 활성화합니다.

Desktop은 사용자 전체에 `xxmi`, 프로젝트에 `xxmi-project`라는 이름으로 MCP 서버를 등록하며 두 서버를 동시에 사용할 수 있습니다. Desktop에서 기존에 `xxmi`로 등록한 프로젝트는 해당 프로젝트를 선택하고 **적용**을 누른 후 Antigravity를 다시 시작하면 새 이름이 적용됩니다.

나히다 에이전트에는 모든 스킬이 포함되며 메모리에서 직접 연결됩니다. 외부 클라이언트는 같은 Windows 계정에서 Desktop을 표준 입출력 모드로 실행합니다. 등록별로 권한을 설정하며 HTTP 서버와 토큰이 필요하지 않습니다. 프로젝트 설정에는 로컬 실행 파일 경로와 등록 ID가 포함되므로 공유 전에 확인합니다. 기존 `xxmi` 설정을 유지하고 스킬만 설치할 수도 있습니다.

기본 스킬 5개는 런타임 진단, 프레임 캡처, 리소스 분석, 프로파일링과 수정 검증에 사용합니다. 추가 스킬에 따라 Blender 등 별도 도구가 필요할 수 있습니다. 자동 업데이트를 선택하면 Desktop 시작 시 관리 중인 스킬을 갱신하고 누락 파일을 복구합니다. 실행 파일이 이동했거나 파일이 누락되면 **적용**으로 복구합니다. **등록 해제** 시 직접 수정한 파일은 유지됩니다. 설정을 읽을 수 없을 때는 **연동 기록 삭제**로 파일을 그대로 두고 권한을 회수합니다.

### HTTP 수동 연결

1. **설정 → 나히다 에이전트 → XXMI MCP 수동 연결 (HTTP)**에서 서버를 활성화하고 권한을 선택한 후 **적용**을 누릅니다. 서버는 기본적으로 꺼져 있으며 토큰을 사용하는 모든 클라이언트에 같은 권한이 적용됩니다.
2. **토큰 복사**를 선택하고 클라이언트를 시작하는 환경의 `NAHIDA_MCP_TOKEN` 변수에 토큰을 설정합니다. 토큰을 프로젝트 파일이나 대화에 입력하지 않습니다.
3. [Codex](https://developers.openai.com/codex/mcp/)는 **Codex 설정 복사**를 선택해 `~/.codex/config.toml`에 설정을 추가하고, [Claude Code](https://code.claude.com/docs/en/mcp)는 **Claude Code 설정 복사**를 선택해 프로젝트의 `.mcp.json`에 설정을 병합합니다.
4. 클라이언트를 다시 시작하고 `xxmi_get_access`로 권한을 확인합니다.

같은 컴퓨터에서 Desktop을 실행한 상태로 유지합니다. 기본 주소는 `http://127.0.0.1:17842/mcp`입니다. 포트가 사용 중이면 포트를 변경하고 설정을 다시 복사합니다. 설정을 적용하면 기존 연결이 종료됩니다. 토큰을 재발급한 경우 환경 변수를 갱신하고 각 클라이언트를 다시 시작합니다. **상태 새로고침**은 활성 세션 목록을 갱신합니다. 요청마다 독립적으로 연결하는 클라이언트는 세션을 유지하지 않습니다.

### 실행 중인 게임 진단

호환 DLL로 게임을 실행하면 Desktop이 기존 GameLink 연결을 오버레이와 MCP 클라이언트 간에 공유합니다. `xxmi_list_sessions`에서 연결된 게임의 `session`을 확인하여 다음 도구에 전달합니다. 재연결 시 ID를 다시 조회합니다. `xxmi_get_session`은 DLL 버전, 그래픽 API 및 지원 기능을 반환합니다.

- **조회** · `xxmi_get_active_mods`와 `xxmi_get_key_bindings`로 활성 모드와 키 설정을 확인합니다. `filter`로 검색하고 다음 페이지의 `offset`에 `next_offset` 값을 지정합니다. 변경 전에 `xxmi_get_variables`와 `xxmi_get_toggle_locks`로 기존 상태를 확인합니다.
- **제어** · `xxmi_set_variables`는 저장된 설정을 변경할 수 있습니다. 각 결과의 값과 `matches`를 확인합니다. `xxmi_set_toggle_lock`은 잠금을 해제하거나 게임을 종료할 때까지 지정한 폴더와 하위 폴더에 적용됩니다. `xxmi_reload_config`가 다시 로드를 완료하면 조회 권한으로 `xxmi_get_diagnostics`에서 해당 프레임의 진단 정보를 확인합니다. 시간 초과 시 재시도하기 전에 상태를 조회합니다.
- **화면** · `xxmi_capture_screen`은 게임 창의 클라이언트 영역을 PNG로 반환합니다. `region`의 `x`, `y`, `width`, `height`는 물리 픽셀 단위입니다. 최소화한 창은 캡처 전에 복원합니다.

### 이벤트 대기와 임시 변경

**읽기** 권한으로 작업 전에 `xxmi_subscribe`를 호출합니다. `session`과 `kinds`를 지정하고 변수 변경은 `names`와 목표 `value`로 필터링합니다. 모든 게임의 연결과 종료를 감시할 때는 세션을 생략합니다. `xxmi_read_events`에 구독 ID를 전달하고 반환된 `cursor`를 다음 요청의 `after`에 지정합니다. `wait_ms`는 최대 45000이며, `collect`를 켜면 지정한 시간 동안 수집합니다. 구독별로 최근 이벤트 256개를 보관합니다. `lost`가 참이면 상태를 다시 조회합니다. 활성 모드와 키 바인딩은 500ms마다 확인하므로 짧은 변화는 누락될 수 있습니다. 진단 정보는 다시 로드할 때 갱신됩니다. 완료 후 `xxmi_unsubscribe`로 해제합니다. 5분 동안 조회하지 않은 구독은 만료됩니다.

**제어** 권한과 `variable_trials` 기능이 있으면 `xxmi_begin_trial`에 `variables`와 `duration_ms`(100~300000)를 전달합니다. 반환된 비공개 `trial` ID와 원래 세션으로 `xxmi_end_trial`을 호출합니다. 게임별로 한 번에 하나의 실험만 실행할 수 있습니다. DLL은 임시 값을 영구 설정에 저장하지 않습니다. 실험 중 변경되어 `preserved`에 표시된 값은 유지합니다. 설정을 다시 로드하면 실험이 끝납니다. 렌더링이 중단된 동안 발생한 기한 만료와 Desktop 연결 종료는 렌더링 재개 시 처리됩니다. 무상태 클라이언트는 ID를 비공개로 보관하고 직접 해제해야 합니다. 복원이 확인되지 않으면 다음 변경 전에 변수 값을 다시 조회합니다.

### 헌팅과 프레임 분석

헌팅 제어 및 렌더링 데이터 수집을 허용합니다. 시작 시점부터 추적하려면 `[Hunting] hunting=1`을 설정합니다. `xxmi_get_hunting`과 `xxmi_get_analysis`로 준비 상태를 확인합니다. D3D11 캡처 컨텍스트가 없으면 게임을 다시 시작해야 합니다.

1. `xxmi_hunt`에 `action=begin`을 전달하고 반환된 `hunt` ID를 비공개로 보관합니다. `kind=ps`로 픽셀 셰이더를 조회한 뒤 `select`와 `target_id`로 대상을 지정하거나 `next`와 `previous`로 이동합니다. `mode`로 표시 방식을 변경하고 `mark`로 설정된 셰이더 덤프를 실행합니다.
2. `xxmi_start_analysis`에 `hunt`와 사용 중인 `trial`을 전달합니다. 로그만 기록하려면 `resources`를 생략합니다. `ib`, `vb`, `cb`, `texture`, `rt_uav`, `depth` 중 필요한 항목을 선택하고 `shader`, `first_draw`, `last_draw`로 범위를 제한합니다. 최대 60프레임, 리소스 수집 시도 4096건, GPU 읽기 512MiB까지 지정할 수 있습니다. 파일은 더 많은 공간을 사용할 수 있습니다.
3. `xxmi_get_analysis`에 `capture`를 전달합니다. `xxmi_cancel_analysis`로 취소한 경우에도 저장이 끝날 때까지 기다립니다. `detail`에서 바인딩 누락이나 한도 초과를 확인하고 `xxmi_list_analysis_files`로 결과를 조회합니다. 파일은 임포터의 캡처 폴더에 남습니다.
4. 임시 변수 변경을 종료한 뒤 `action=end`로 헌팅 상태를 복원합니다. 헌팅을 조작할 때마다 사용 기한이 2분 연장됩니다.

### 캡처한 드로 호출 분석

`xxmi_get_analysis`에서 종료 상태를 확인한 뒤 `xxmi_list_captures`로 목록을 조회합니다. 연결 중에는 작업 시작 시점부터 30분간 결과를 최대 16개 보관합니다. 무상태 클라이언트는 `captures`에 보관한 비공개 ID를 지정합니다. 접근 기한이 지나도 파일은 남습니다.

1. `xxmi_search_draws`에 16자리 `shader`, 8자리 리소스 `hash` 또는 `slot`을 지정합니다. 해시 앞의 0도 포함합니다. `index`와 `vertex`는 로그에 기록된 범위 안의 위치를 검색합니다. `xxmi_get_draw`로 호출과 바인딩을 조회합니다. D3D11은 로그 시작 이후의 상태 변경을 추적합니다. 모드 명령에는 오버라이드 이름만 기록되고 바인딩 정보가 없을 수 있습니다. D3D12와 Vulkan의 명령 기록 순서는 GPU 실행 순서와 다를 수 있습니다.
2. `xxmi_search_bindings`에 `file_format=dds`를 지정해 이미지를 찾습니다. `reference`에 로그의 지문을 지정하면 유사한 바인딩부터 반환합니다. v1 지문을 수집하려면 텍스처를 로드하기 전에 `[Rendering] analyse_fingerprints=1`을 설정합니다. `xxmi_fingerprint_distance`는 v1의 64바이트별 절대 차이 합계와 dHash의 서로 다른 비트 수를 각각 계산합니다.
3. `session`, `capture`와 바인딩의 `resource`를 전달합니다. `xxmi_read_resource`는 최대 64KiB를 읽고 `xxmi_preview_texture`는 RGB 또는 개별 채널을 PNG로 반환합니다. DDS 내의 `mip`과 `layer`를 지정할 수 있습니다. `xxmi_compare_textures`에 `before`와 `after`를 지정해 두 결과를 비교합니다. 뷰 포맷과 밉 선택, 이후 쓰기 작업에 따라 파일과 런타임의 값이 다를 수 있습니다.

로그가 256MiB, 호출이 5만 건, 바인딩이 15만 건에 도달하면 캡처 범위를 줄입니다. DDS 디코딩은 최대 128MiB, 기본 밉 16,777,216픽셀의 2D 이미지를 지원합니다. Desktop은 요청 시 색인을 만들고 최근 사용한 색인 두 개를 보관합니다.

### 버퍼·셰이더·명령 실행 분석

캡처 전에 `xxmi_get_analysis`의 `metadata`를 확인합니다. 지원하는 경우 드로 범위를 좁히고 `resources=["ib","vb","cb"]`, `formats=["buf"]`, `metadata=["bindings","commands"]`를 지정합니다. 이전 DLL에서는 `metadata`를 생략하고 `buf`와 `txt`를 함께 지정해 메시 레이아웃을 기록합니다. 캡처가 끝나면 누락된 리소스를 확인합니다.

- `xxmi_inspect_buffer`는 드로에서 참조한 정점을 검사합니다. `preview="uv"` 또는 `"front"`를 지정하면 PNG를 반환합니다. UV 범위 이탈은 타일링 때문일 수 있습니다. Vulkan의 `ATTRIBUTE` 위치에는 확인된 시맨틱만 지정합니다.
- `xxmi_diff_cb`는 `before`와 `after`의 상수 버퍼를 비교합니다. 각 항목에 `capture`, `draw`와 필요한 경우 `vs-cb0` 같은 슬롯을 지정합니다. `baseline`, `repeat`, `restored`를 추가하면 변화가 반복되는지 확인합니다. 행렬 후보는 추정값입니다.
- `xxmi_inspect_shader`에 셰이더 단계와 드로 ID 또는 16자리 해시를 지정합니다. 시그니처와 리소스 선언을 기록하려면 셰이더가 생성되기 전에 `[Hunting] capture_shader_fingerprints=1`을 설정합니다.
- `xxmi_trace_override`는 기록된 분기 결과와 실행 순서를 표시합니다. 슬롯 이력은 `view="binding_history"`로 조회합니다. `compare`에 두 번째 캡처와 드로를 지정하면 첫 차이를 확인합니다. 명령이 요청한 바인딩과 실제로 관측된 바인딩을 구분합니다.
- 업데이트 전에 `xxmi_match_broken_hashes`의 `action="save_baseline"`으로 기준 데이터를 저장합니다. 재실행 후 `action="match"`에 저장한 `baseline`과 새 `capture`를 지정합니다. 화면에 없는 리소스도 검색에서 누락될 수 있으므로 INI를 편집하기 전에 후보별 근거를 확인합니다.
- `xxmi_trigger_binding`에 현재 `binding_id`와 고유한 16진수 `operation_id`를 지정합니다. 토글에는 `press`, 순환에는 `next` 또는 `previous`, 키를 누른 상태로 유지하려면 `hold`와 `hold_ms`(1~5000밀리초)를 지정합니다. 같은 세션에서 `release`로 먼저 해제할 수 있습니다. INI 명령이 실행되며 토글 잠금이 적용됩니다.
- 읽기·제어·화면 권한이 있으면 `xxmi_sweep_variants`로 번호가 표시된 PNG 비교 시트를 생성합니다. 표기 순서대로 `targets`를 지정합니다. 기본 `trial` 모드는 변수 값을 미리 봅니다. `binding` 모드는 INI 명령을 실행하므로 다른 효과가 남을 수 있습니다. `restored`와 `stop_reason`을 확인합니다.
- GPU 장치 손실 후에는 연결이 끊겨도 읽기·분석 권한으로 `xxmi_get_gpu_fault`에 임포터 키를 지정해 조회합니다. `action="list"`는 보존된 기록을 보여 줍니다. 복구된 지연이나 드로우 후보만으로 원인을 확정할 수 없습니다.

### 프레임 시간 비교

프로파일링 권한을 켭니다. `xxmi_start_profile`에 세션과 `warmup=60`, `frames=600`을 지정합니다. 임시 변수를 시험할 때는 trial ID를 포함합니다. 반환된 ID로 `xxmi_get_profile`을 호출합니다. `view=spikes`는 `spike_ms` 초과 구간, `frames`는 전체 표본, `metrics`는 항목별 비용을 표시합니다. `xxmi_finish_profile`에서 `stop`은 측정을 종료하고 `cancel`은 취소합니다. 같은 조건에서 반복한 뒤 `xxmi_compare_profiles`로 비교합니다. 표준편차, 표본 수, 설정을 함께 확인합니다.

Present 간격을 ms 단위로 측정합니다. FPS는 1000을 평균 간격으로 나눈 값입니다. 백분위수는 순위를 올림하여 구합니다. 1% Low는 1000을 가장 느린 1%의 평균 간격으로 나눈 값이며 표본 수는 올림합니다. 표준편차는 모집단 기준입니다. `thread_cpu`는 Present를 호출한 단일 스레드의 평균 CPU 시간을 추정합니다. `detail`은 추가 부하가 발생합니다. CPU 구간은 대기를 포함하며 서로 겹칠 수 있습니다. GPU 시간은 측정 가능한 D3D11 프레임 작업 또는 D3D12와 Vulkan의 큐 작업에 한정됩니다. 누락된 값은 알 수 없습니다. 상세 측정은 GPU 결과를 받기 위해 최대 8회의 추가 Present를 기다립니다. 장면 변경 전에 요약을 수집합니다.

### 조건부 수집과 스냅샷 비교

`xxmi_collect`에 연결된 세션과 저장할 항목을 지정합니다. `when`을 생략하면 즉시 수집합니다. 다음 예시는 변수 변경을 기다립니다. 세션과 변수 이름은 실제 값으로 바꿉니다.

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

- `active_mod`는 최근 60프레임 동안 활성화된 INI 경로를 `name`과 정확히 대조합니다. `diagnostic`은 `name`으로 문자열을, `level`로 심각도를 지정합니다. 두 조건은 `new_only`가 참이면 변경 후부터 확인합니다. 모드는 주기적으로 조회하므로 짧은 활성 구간을 놓칠 수 있습니다.
- `draw`는 `when.draw`에 검색 조건을 넣고 `analysis`에 세션을 포함한 `xxmi_start_analysis` 인수를 지정합니다. 검색 구간에서 선택한 리소스를 저장하며 텍스처 해시는 기록된 바인딩을 필터링합니다. `frame_time`은 `profile`에 `session`, `frames`, `spike_ms`를 지정합니다. 두 조건은 구간 종료 후 첫 일치 항목을 사용합니다. 측정 구간은 `wait_ms`(최대 40000)보다 짧게 지정합니다. 시간 초과 시 취소를 요청하며 반환된 작업은 종료 상태까지 확인합니다.
- 그 밖의 수집 작업은 조건 확인 후 시작됩니다. 조건 발생 시점, 캡처 시작 프레임, 캡처 내 상대 프레임, 화면 수집 시각은 각각 다를 수 있습니다. 지난 프레임의 화면은 복구할 수 없습니다. 부분 수집 시 `issues`와 작업 상세 정보를 확인합니다. 바인딩 누락으로 판정이 불가능할 수 있습니다. GPU 데이터를 읽을 때 렌더링이 지연될 수 있으며 리소스 파일은 백그라운드에서 저장됩니다.

`xxmi_get_snapshot`에 `state.snapshot` 값과 `image=true`를 지정하면 PNG를 받습니다. 세션이 유지되는 동안 최근 12개를 최대 15분간 보관합니다. 허용된 편집 도구로 파일을 수정하고 설정을 다시 로드한 뒤 같은 항목을 수집합니다. 두 ID를 `xxmi_compare_snapshots`에 전달해 변수, 활성 INI, 진단 및 픽셀 차이를 확인합니다. 영역 비교 시 `region`은 저장된 이미지의 픽셀 좌표입니다. `xxmi_compare_draws`에는 캡처 ID와 드로 ID 두 쌍을 지정해 호출 및 슬롯 변경을 확인합니다. 검증 후 임시 변수와 Hunting 상태를 복원합니다.
