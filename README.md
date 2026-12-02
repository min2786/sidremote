# SID Remote — 원격 제어 프로그램

원격 제어할 컴퓨터에 **SID Remote 프로그램**을 설치해 두고, 관리자는 **웹페이지**에 로그인해서 그 컴퓨터를 제어합니다.

```
 [관리자 브라우저]  ←── WebRTC 직접 연결(P2P, 가장 빠름) ──→  [원격 컴퓨터: SIDRemote.exe]
         │                                                        │
         └──────── Cloudflare 중계 서버 (로그인·목록·연결 신호) ────────┘
                    ※ 회사 방화벽 등으로 P2P가 안 되면 자동으로 서버 중계
```

## 폴더 구조

| 폴더 | 내용 |
|---|---|
| `agent/` | 윈도우 프로그램 (Go). 트레이 상주, 자동 실행, 자동 업데이트, 화면 캡처·입력 제어 |
| `server/` | 중계 서버 + 웹페이지 (Cloudflare Workers + Durable Object) |
| `installer/` | 설치파일 스크립트 (Inno Setup) |
| `branding/` | 회사 로고 원본·아이콘 |
| `.github/workflows/` | 태그를 올리면 설치파일을 자동으로 만들어 Release에 올림 |

## 처음 한 번 설정

### 1) 저장소 공개 전환
자동 업데이트와 "프로그램 내려받기" 링크가 GitHub Release를 쓰므로 저장소가 **공개(Public)** 여야 합니다.
(Settings → General → Danger Zone → Change visibility)

### 2) 서버 배포 (Cloudflare)
sidweb 때와 같은 방식입니다.
1. Cloudflare 대시보드 → **Workers & Pages** → **Create** → **Import a repository** → `min2786/sidremote`
2. **Root directory(루트 디렉터리)** 는 비워 두면 됩니다 (저장소 맨 위의 `wrangler.jsonc` 가 `server` 폴더를 배포)
3. 배포 명령은 기본값(`npx wrangler deploy`) 그대로 → 배포
4. 주소가 `https://sidremote.min-d85.workers.dev` 로 생깁니다.
   - 다른 주소가 되면 GitHub 저장소 Settings → Secrets and variables → Actions → **Variables** 에
     `SIDREMOTE_SERVER` = 실제 주소 를 추가한 뒤 새 버전을 배포하세요.

### 3) 프로그램 배포 (자동)
`v1.0.0` 같은 태그를 올리면 GitHub Actions가 자동으로 만듭니다.
- `SIDRemote-Setup.exe` — 설치파일
- `SIDRemote.exe` — 자동 업데이트용
- `checksums.txt` — 업데이트 파일 검증용

새 버전 배포: **Actions → Release → Run workflow** 에 버전(예: `1.0.1`) 입력, 또는 `git tag v1.0.1 && git push --tags`.
설치된 컴퓨터들은 3시간마다 확인해서 **원격 제어 중이 아닐 때** 자동으로 업데이트합니다.

## 사용 방법

1. 원격 제어할 컴퓨터에서 `SIDRemote-Setup.exe` 설치
   - 서명되지 않은 프로그램이라 "Windows의 PC 보호" 창이 뜨면 **추가 정보 → 실행**
2. 설치가 끝나면 설정 창이 열림 → **접속 비밀번호** 지정 (이 비밀번호를 알아야만 원격 접속 가능)
3. 웹페이지(`https://sidremote.min-d85.workers.dev`) 에 관리자로 로그인 (초기: `admin` / `1111` → **바로 변경하세요**)
4. 새 컴퓨터가 **승인 대기** 로 나타남 → 우리 회사 컴퓨터가 맞으면 **승인**
5. **원격 접속** → 그 컴퓨터의 접속 비밀번호 입력 → 제어

### 뷰어 도구 막대
| 아이콘 | 기능 |
|---|---|
| 한 화면씩 / 모두 보기 | 듀얼 모니터일 때 한 모니터씩 볼지, 모든 모니터를 한 화면에 볼지 선택 |
| ◀ [1][2] ▶ | 모니터 전환 (실제 모니터 배치 모양대로 표시, 단축키 Ctrl+Alt+←/→) |
| 맞춤 / 원본 | 창 크기에 맞추기 ↔ 원본 크기(스크롤) |
| 속도 우선 / 균형 / 화질 우선 | 네트워크가 느리면 속도 우선 (해상도 절반) |
| 클립보드 보내기·가져오기 | 텍스트 복사·붙여넣기 주고받기 |
| 전체 화면 | Win키, Alt+Tab 등 단축키도 원격으로 전달 |
| 상태 표시 | `직접 연결(P2P)` / `서버 중계`, 초당 프레임, 지연(ms), 전송량 |

### 원격 컴퓨터 쪽
- 작업 표시줄 트레이의 **sid 아이콘** → 설정 열기 / 원격 연결 모두 끊기 / 업데이트 확인 / 자동 실행 켜기·끄기 / 종료
- 누군가 제어 중이면 트레이 아이콘에 "원격 제어 중 (n명)" 표시, 설정 창에서 접속자 확인·차단 가능
- 비밀번호 5번 틀리면 1분 잠금. 비밀번호를 바꾸면 기존 연결은 모두 끊김
- 설정·로그 위치: `%APPDATA%\SIDRemote\` (`config.json`, `agent.log`)

### 관리자 비밀번호를 잊었을 때
1. Cloudflare 대시보드 → Workers 및 Pages → **sidremote** → **설정** → **변수 및 비밀** → **추가**
2. 유형 **비밀(Secret)**, 이름 `ADMIN_RESET_PASSWORD`, 값에 새 비밀번호(예: `1111`) → **배포**
3. `admin` 계정이 그 비밀번호로 바뀝니다 (같은 값은 한 번만 적용). 로그인 후 이 변수는 지워 주세요.

## 속도 최적화 방식
- **P2P 직접 연결**(WebRTC) 우선 → 서버를 거치지 않아 지연 최소화
- 화면을 128×128 조각으로 나눠 **바뀐 부분만** 전송, 여러 CPU 코어로 동시에 압축
- 브라우저가 화면을 다 그린 뒤 응답(ack)해야 다음 화면을 보냄 → 느린 네트워크에서도 지연이 쌓이지 않음
- 마우스 이동은 8ms 단위로 묶어 전송, 휠은 16ms 단위
- 화면 배율(125%, 150%) 모니터에서도 좌표가 정확하도록 DPI 인식 모드로 실행

## 현재 한계 (다음 단계 후보)
- 프로그램이 **일반 사용자 권한**으로 실행되므로, **관리자 권한 창·UAC 확인 창·잠금 화면(로그인 화면)** 은 조작할 수 없고 Ctrl+Alt+Del도 보낼 수 없습니다. → Windows 서비스 방식으로 바꾸면 해결 가능
- 화면 압축은 JPEG 조각 방식입니다. 동영상처럼 화면 전체가 계속 바뀌면 전송량이 커집니다. → 하드웨어 H.264 인코딩으로 개선 가능
- 파일 전송·음성은 아직 없습니다.

## 개발
```bash
# 서버 로컬 실행
cd server && npm install && npx wrangler dev

# 에이전트 (윈도우가 아닌 곳에서는 움직이는 테스트 화면을 보냄)
cd agent && go run . --server http://127.0.0.1:8787
# 윈도우용 빌드
GOOS=windows GOARCH=amd64 go build -ldflags "-H=windowsgui" -o SIDRemote.exe .
```
