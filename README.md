# cd2

CloudDrive2 的命令列工具。單一執行檔，常用操作有短命令，其餘 API 都能直接呼叫。

這是非官方工具，需要一個執行中的 CloudDrive2。

## 安裝

從 [Releases](https://github.com/fumirata/cd2/releases/latest) 下載對應系統的檔案即可使用，或用 Go 安裝：

```bash
go install github.com/fumirata/cd2/v2@latest
```

Linux x86_64：

```bash
curl -fL -o /usr/local/bin/cd2 https://github.com/fumirata/cd2/releases/latest/download/cd2-linux-amd64
chmod 755 /usr/local/bin/cd2
```

## 用法

```bash
cd2 ls -l /115open
cd2 mkdir -p /115open/a/b
cd2 put *.mkv /115open/a           # 上傳，存入網盤後才結束
cd2 get /115open/a/檔案 /hy-tmp     # 下載
cd2 cat /115open/a.tar | tar x
cd2 mv /115open/舊名 /115open/新名
cd2 rm -r /115open/a               # 移到回收站
cd2 search 關鍵字 /115open | grep mkv
cd2 token create 名稱              # 建立唯讀令牌並印出
```

`cd2 --help` 列出全部命令，`cd2 命令 --help` 查看選項。介面遵循 *nix 慣例：

- 網盤路徑一律是完整路徑，例如 `/115open/a`。
- 成功時不輸出訊息。錯誤寫到標準錯誤，結束碼 0 是成功、1 是失敗、2 是用法錯誤。
- 結果每行一筆，欄位以 Tab 分隔，沒有標題。`token ls` 加 `-l` 才會顯示令牌本身。需要 JSON 時改用 `cd2 api`。
- 短選項可以合寫（`-rf`），`--` 之後都不是選項。
- 處理資料夾時，`rm` 和 `cp` 要加 `-r`。
- `cp` 和 `mv` 不會取代同名檔案，除非加 `-f`；同名資料夾一律不取代。
- `cp`、`mv` 和 `put` 等到真正完成才結束，中斷後伺服器仍可能繼續傳輸。

## 任意 API

```bash
cd2 api --list offline                                     # 搜尋方法
cd2 api CreateFolder --help                                # 查看欄位
cd2 api CreateFolder parentPath=/115open folderName=a      # 呼叫
echo '{"path":"/115open"}' | cd2 api GetSubFiles -         # 從標準輸入讀取 JSON
```

不加 `--help` 就會真的執行。刪除、登出、關閉服務等難以復原的方法會先詢問；在腳本裡無法詢問，必須加 `-y`，例如 `cd2 api -y ShutdownService`。

- 巢狀欄位寫 `a.b=值`，重複同一個列表欄位會累加，也可以直接給 JSON 值。
- 密碼等敏感內容請用 `-` 從標準輸入傳入，避免出現在程序列表。
- 串流方法每行輸出一則 JSON，按 Ctrl+C 結束。

## 連線

預設連到 `127.0.0.1:19798`，可用 `CD2_SERVER` 修改。`http` 連線未加密，跨機器請走 SSH 通道。

令牌在 CloudDrive2 網頁介面建立。程式依序取自 `CD2_TOKEN`，其次是本機服務的 `/opt/clouddrive2/config/api_tokens.json`，最後用 `CD2_USER`、`CD2_PASS`（與 `CD2_TOTP`）登入。

## 注意

- `search` 會在搜尋的資料夾裡留下虛擬的 `[Search]關鍵字` 資料夾，重啟服務後消失。剛上傳的檔案可能要等幾秒才搜得到。
- 上鎖的加密資料夾顯示為 `….cdcrypto`，`unlock` 要用這個路徑，密碼從標準輸入讀取。
- 在 Windows 的 Git Bash 裡，要先執行 `export MSYS_NO_PATHCONV=1`，否則網盤路徑會被改寫成本機路徑。

## 開發

```powershell
go test .
./build.ps1    # 輸出到 dist/
```

推送 `v1.2.3` 這樣的標籤，GitHub Actions 就會測試、編譯並發布。

`clouddrive.proto` 是 [CloudDrive2 官方](https://www.clouddrive2.com/api/CloudDrive2_gRPC_API_Guide.html)的 API 定義。更新 API 時，換掉這個檔案再重新編譯即可。

## 授權

[MIT](LICENSE)。`clouddrive.proto` 來自 CloudDrive2 官方，不在此授權範圍內。
