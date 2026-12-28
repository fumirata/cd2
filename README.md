# cd2

CloudDrive2 的命令列工具。單一執行檔，常用操作有短命令，其餘 API 都能直接呼叫。

這是非官方工具，需要一個執行中的 CloudDrive2。

## 安裝

從 [Releases](https://github.com/fumirata/cd2/releases/latest) 下載對應系統的檔案即可使用，或用 Go 安裝：

```bash
go install github.com/fumirata/cd2@latest
```

Linux x86_64：

```bash
curl -fL -o /usr/local/bin/cd2 https://github.com/fumirata/cd2/releases/latest/download/cd2-linux-amd64
chmod 755 /usr/local/bin/cd2
```

## 常用命令

```bash
cd2 ls /115open
cd2 find /115open 關鍵字
cd2 get /115open/檔案 /hy-tmp      # 下載
cd2 put 檔案 /115open/資料夾        # 上傳，存入網盤後才結束
cd2 help                          # 全部命令
```

列表以 Tab 分隔，加 `--json` 輸出完整資料。`rm` 移到回收站，`rmperm` 永久刪除。

## 任意 API

```bash
cd2 api offline                   # 搜尋方法
cd2 api AddOfflineFiles           # 查看說明與欄位
cd2 AddOfflineFiles urls='magnet:?xt=...' toFolder=/115open/下載
echo '{"path":"/115open"}' | cd2 GetSubFiles -
```

- 巢狀欄位寫 `a.b=值`，重複同一個列表欄位會累加，也可以直接給 JSON 值。
- 密碼等敏感內容請用 `-` 從標準輸入傳入，避免出現在程序列表。
- 串流方法每行輸出一則 JSON，按 Ctrl+C 結束。

## 連線

預設連到 `127.0.0.1:19798`，可用 `CD2_SERVER` 修改。`http` 連線未加密，跨機器請走 SSH 通道。

令牌在 CloudDrive2 網頁介面建立。程式依序取自 `CD2_TOKEN`，其次是本機服務的 `/opt/clouddrive2/config/api_tokens.json`，最後用 `CD2_USER`、`CD2_PASS`（與 `CD2_TOTP`）登入。

## 注意

- `mkdir` 會自動建立不存在的上層資料夾。
- `find` 會讓網盤根目錄出現虛擬的 `[Search]關鍵字` 資料夾，重啟服務後消失。
- 上鎖的加密資料夾顯示為 `….cdcrypto`，`unlock` 要用這個路徑。

## 開發

```powershell
go test .
./build.ps1    # 輸出到 dist/
```

推送 `v1.2.3` 這樣的標籤，GitHub Actions 就會測試、編譯並發布。

`clouddrive.proto` 是 [CloudDrive2 官方](https://www.clouddrive2.com/api/CloudDrive2_gRPC_API_Guide.html)的 API 定義。更新 API 時，換掉這個檔案 再重新編譯即可。常用命令是 `commands.go` 裡的一張表，測試會檢查它與 API 定義是否一致。

## 授權

[MIT](LICENSE)。`clouddrive.proto` 來自 CloudDrive2 官方，不在此授權範圍內。
