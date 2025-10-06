package main

import (
	"context"
	"fmt"
	"html/template"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-routeros/routeros"
	"github.com/joho/godotenv"
)

type Config struct {
	IP       string
	Port     string
	User     string
	Password string
}

type InterfaceStats struct {
	Name       string
	RxBytes    string
	TxBytes    string
	RxTotal    string
	TxTotal    string
	Running    bool
	Enabled    bool
	Type       string
	MACAddress string
}

type SystemInfo struct {
	Identity    string
	Version     string
	Uptime      string
	BoardName   string
	CPU         string
	MemoryTotal string
}

type Metrics struct {
	SystemInfo  SystemInfo
	CPUUsage    string
	MemoryUsage string
	Interfaces  []InterfaceStats
	Timestamp   time.Time
	Error       string
}

var config Config

func loadConfig() {
	// Загрузка .env файла если существует
	godotenv.Load()

	config = Config{
		IP:       getEnv("MIKROTIK_IP", "192.168.88.1"),
		Port:     getEnv("MIKROTIK_PORT", "8728"),
		User:     getEnv("MIKROTIK_USER", "admin"),
		Password: getEnv("MIKROTIK_PASSWORD", ""),
	}
}

func getEnv(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

// DialWithTimeout создает подключение с таймаутом
func DialWithTimeout(addr, user, password string, timeout time.Duration) (*routeros.Client, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	var client *routeros.Client
	var err error

	done := make(chan bool)

	go func() {
		client, err = routeros.Dial(addr, user, password)
		close(done)
	}()

	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("таймаут подключения к %s", addr)
	case <-done:
		return client, err
	}
}

// Проверка доступности порта
func isPortOpen(host string, port string, timeout time.Duration) bool {
	target := net.JoinHostPort(host, port)
	conn, err := net.DialTimeout("tcp", target, timeout)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// parseUptime преобразует строку uptime в читаемый формат
func parseUptime(uptimeStr string) string {
	// Uptime в формате "1d2h3m4s"
	days := 0
	hours := 0
	minutes := 0
	seconds := 0

	// Парсим дни
	if idx := strings.Index(uptimeStr, "d"); idx != -1 {
		days, _ = strconv.Atoi(uptimeStr[:idx])
		uptimeStr = uptimeStr[idx+1:]
	}

	// Парсим часы
	if idx := strings.Index(uptimeStr, "h"); idx != -1 {
		hours, _ = strconv.Atoi(uptimeStr[:idx])
		uptimeStr = uptimeStr[idx+1:]
	}

	// Парсим минуты
	if idx := strings.Index(uptimeStr, "m"); idx != -1 {
		minutes, _ = strconv.Atoi(uptimeStr[:idx])
		uptimeStr = uptimeStr[idx+1:]
	}

	// Парсим секунды
	if idx := strings.Index(uptimeStr, "s"); idx != -1 {
		seconds, _ = strconv.Atoi(uptimeStr[:idx])
	}

	var parts []string
	if days > 0 {
		parts = append(parts, fmt.Sprintf("%d д.", days))
	}
	if hours > 0 {
		parts = append(parts, fmt.Sprintf("%d ч.", hours))
	}
	if minutes > 0 {
		parts = append(parts, fmt.Sprintf("%d м.", minutes))
	}
	if seconds > 0 || len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("%d с.", seconds))
	}

	return strings.Join(parts, " ")
}

func getMikrotikMetrics() (*Metrics, error) {
	// Сначала проверяем доступность порта
	if !isPortOpen(config.IP, config.Port, 3*time.Second) {
		return nil, fmt.Errorf("MikroTik недоступен по адресу %s:%s", config.IP, config.Port)
	}

	// Подключаемся с таймаутом
	client, err := DialWithTimeout(config.IP+":"+config.Port, config.User, config.Password, 5*time.Second)
	if err != nil {
		return nil, fmt.Errorf("ошибка подключения: %v", err)
	}
	defer client.Close()

	// Получение системной информации
	reply, err := client.Run("/system/resource/print")
	if err != nil {
		return nil, fmt.Errorf("ошибка получения системной информации: %v", err)
	}

	cpuUsage := "0%"
	uptime := ""
	memoryUsage := "0%"
	memoryTotal := ""
	cpuModel := ""
	boardName := ""

	if len(reply.Re) > 0 {
		if cpu, exists := reply.Re[0].Map["cpu-load"]; exists {
			cpuUsage = cpu
		}
		if uptimeVal, exists := reply.Re[0].Map["uptime"]; exists {
			uptime = parseUptime(uptimeVal)
		}
		if memory, exists := reply.Re[0].Map["memory-usage"]; exists {
			memoryUsage = memory
		}
		if total, exists := reply.Re[0].Map["total-memory"]; exists {
			memoryTotal = total
		}
		if cpu, exists := reply.Re[0].Map["cpu"]; exists {
			cpuModel = cpu
		}
		if board, exists := reply.Re[0].Map["board-name"]; exists {
			boardName = board
		}
	}

	// Получение identity и версии
	identityReply, err := client.Run("/system/identity/print")
	if err != nil {
		return nil, fmt.Errorf("ошибка получения identity: %v", err)
	}

	identity := ""
	if len(identityReply.Re) > 0 {
		if id, exists := identityReply.Re[0].Map["name"]; exists {
			identity = id
		}
	}

	// Получение текущей версии ROS
	resourceReply, err := client.Run("/system/resource/print")
	if err != nil {
		return nil, fmt.Errorf("ошибка получения версии: %v", err)
	}

	version := ""
	if len(resourceReply.Re) > 0 {
		if ver, exists := resourceReply.Re[0].Map["version"]; exists {
			version = ver
		}
	}

	systemInfo := SystemInfo{
		Identity:    identity,
		Version:     version,
		Uptime:      uptime,
		BoardName:   boardName,
		CPU:         cpuModel,
		MemoryTotal: memoryTotal,
	}

	// Получение списка интерфейсов с их статусом
	reply, err = client.Run("/interface/print")
	if err != nil {
		return nil, fmt.Errorf("ошибка получения интерфейсов: %v", err)
	}

	var interfaces []InterfaceStats
	for _, re := range reply.Re {
		interfaceName := re.Map["name"]
		if interfaceName == "" {
			continue
		}

		// Пропускаем виртуальные интерфейсы кроме bridge
		if interfaceName == "loopback" {
			continue
		}

		// Проверяем статус интерфейса
		running := re.Map["running"] == "true"
		enabled := re.Map["disabled"] == "false"

		// Показываем только включенные интерфейсы
		if !enabled {
			continue
		}

		// Получение типа интерфейса и MAC-адреса
		interfaceType := re.Map["type"]
		macAddress := re.Map["mac-address"]

		// Получение текущей скорости для интерфейса
		var rxBytes, txBytes string
		if running {
			statsReply, err := client.Run("/interface/monitor-traffic", "=interface="+interfaceName, "=once=")
			if err != nil {
				log.Printf("Ошибка получения статистики для интерфейса %s: %v", interfaceName, err)
				rxBytes = "0"
				txBytes = "0"
			} else if len(statsReply.Re) > 0 {
				if rx, exists := statsReply.Re[0].Map["rx-bits-per-second"]; exists {
					rxBytes = rx
				} else {
					rxBytes = "0"
				}
				if tx, exists := statsReply.Re[0].Map["tx-bits-per-second"]; exists {
					txBytes = tx
				} else {
					txBytes = "0"
				}
			}
		} else {
			rxBytes = "0"
			txBytes = "0"
		}

		// Получение общего трафика (bytes)
		var rxTotal, txTotal string
		trafficReply, err := client.Run("/interface/print", "?name="+interfaceName)
		if err == nil && len(trafficReply.Re) > 0 {
			if rx, exists := trafficReply.Re[0].Map["rx-byte"]; exists {
				rxTotal = rx
			} else {
				rxTotal = "0"
			}
			if tx, exists := trafficReply.Re[0].Map["tx-byte"]; exists {
				txTotal = tx
			} else {
				txTotal = "0"
			}
		} else {
			rxTotal = "0"
			txTotal = "0"
		}

		interfaces = append(interfaces, InterfaceStats{
			Name:       interfaceName,
			RxBytes:    rxBytes,
			TxBytes:    txBytes,
			RxTotal:    rxTotal,
			TxTotal:    txTotal,
			Running:    running,
			Enabled:    enabled,
			Type:       interfaceType,
			MACAddress: macAddress,
		})
	}

	return &Metrics{
		SystemInfo:  systemInfo,
		CPUUsage:    cpuUsage,
		MemoryUsage: memoryUsage,
		Interfaces:  interfaces,
		Timestamp:   time.Now(),
	}, nil
}

func formatSpeed(bits string) string {
	if bits == "" || bits == "0" {
		return "0 bps"
	}

	// Пытаемся преобразовать строку в число
	val, err := strconv.ParseFloat(bits, 64)
	if err != nil {
		return bits + " bps"
	}

	switch {
	case val >= 1000000000:
		return fmt.Sprintf("%.2f Gbps", val/1000000000)
	case val >= 1000000:
		return fmt.Sprintf("%.2f Mbps", val/1000000)
	case val >= 1000:
		return fmt.Sprintf("%.2f Kbps", val/1000)
	default:
		return fmt.Sprintf("%.0f bps", val)
	}
}

func formatBytes(bytesStr string) string {
	if bytesStr == "" || bytesStr == "0" {
		return "0 B"
	}

	bytes, err := strconv.ParseFloat(bytesStr, 64)
	if err != nil {
		return bytesStr + " B"
	}

	switch {
	case bytes >= 1099511627776: // 1 TB
		return fmt.Sprintf("%.2f TB", bytes/1099511627776)
	case bytes >= 1073741824: // 1 GB
		return fmt.Sprintf("%.2f GB", bytes/1073741824)
	case bytes >= 1048576: // 1 MB
		return fmt.Sprintf("%.2f MB", bytes/1048576)
	case bytes >= 1024: // 1 KB
		return fmt.Sprintf("%.2f KB", bytes/1024)
	default:
		return fmt.Sprintf("%.0f B", bytes)
	}
}

func formatMemory(bytesStr string) string {
	return formatBytes(bytesStr)
}

func parsePercentage(percentStr string) float64 {
	percentStr = strings.TrimSuffix(percentStr, "%")
	val, err := strconv.ParseFloat(percentStr, 64)
	if err != nil {
		return 0
	}
	return val
}

func parseBytes(bitsStr string) float64 {
	val, err := strconv.ParseFloat(bitsStr, 64)
	if err != nil {
		return 0
	}
	return val
}

func metricsHandler(w http.ResponseWriter, r *http.Request) {
	var metrics *Metrics
	var err error

	metrics, err = getMikrotikMetrics()
	if err != nil {
		metrics = &Metrics{
			Error:     err.Error(),
			Timestamp: time.Now(),
		}
	}

	tmpl := `<!DOCTYPE html>
<html>
<head>
    <title>MikroTik Monitor</title>
    <meta http-equiv="refresh" content="10">
    <style>
        * {
            margin: 0;
            padding: 0;
            box-sizing: border-box;
        }
        body { 
            font-family: 'Segoe UI', Tahoma, Geneva, Verdana, sans-serif; 
            background: linear-gradient(135deg, #667eea 0%, #764ba2 100%);
            min-height: 100vh;
            padding: 20px;
        }
        .container {
            max-width: 100%;
            margin: 0 auto;
        }
        .header {
            background: rgba(255, 255, 255, 0.95);
            padding: 25px;
            border-radius: 15px;
            margin-bottom: 25px;
            box-shadow: 0 8px 32px rgba(0,0,0,0.1);
            backdrop-filter: blur(10px);
        }
        .system-info {
            display: grid;
            grid-template-columns: repeat(auto-fit, minmax(300px, 1fr));
            gap: 20px;
            margin-top: 20px;
        }
        .info-card {
            background: linear-gradient(135deg, #f093fb 0%, #f5576c 100%);
            color: white;
            padding: 20px;
            border-radius: 12px;
            box-shadow: 0 4px 15px rgba(0,0,0,0.2);
        }
        .info-card h3 {
            margin-bottom: 10px;
            font-size: 1.1em;
            opacity: 0.9;
        }
        .info-card .value {
            font-size: 1.4em;
            font-weight: bold;
        }
        .metrics-grid {
            display: grid;
            grid-template-columns: repeat(auto-fit, minmax(350px, 1fr));
            gap: 20px;
            margin-bottom: 25px;
        }
        .metric-card {
            background: rgba(255, 255, 255, 0.95);
            padding: 25px;
            border-radius: 15px;
            box-shadow: 0 8px 32px rgba(0,0,0,0.1);
            backdrop-filter: blur(10px);
            border-left: 5px solid;
        }
        .metric-card.cpu {
            border-left-color: #ff6b6b;
        }
        .metric-card.memory {
            border-left-color: #4ecdc4;
        }
        .metric-card h3 {
            color: #333;
            margin-bottom: 15px;
            display: flex;
            align-items: center;
            gap: 10px;
        }
        .metric-value {
            font-size: 2.5em;
            font-weight: bold;
            color: #2c3e50;
        }
        .interfaces-grid {
            display: grid;
            grid-template-columns: repeat(auto-fill, minmax(400px, 1fr));
            gap: 20px;
        }
        .interface-card {
            background: rgba(255, 255, 255, 0.95);
            padding: 25px;
            border-radius: 15px;
            box-shadow: 0 8px 32px rgba(0,0,0,0.1);
            backdrop-filter: blur(10px);
            transition: transform 0.3s ease;
        }
        .interface-card:hover {
            transform: translateY(-5px);
        }
        .interface-header {
            display: flex;
            justify-content: between;
            align-items: center;
            margin-bottom: 20px;
            padding-bottom: 15px;
            border-bottom: 2px solid #f8f9fa;
        }
        .interface-name {
            font-size: 1.4em;
            font-weight: bold;
            color: #2c3e50;
        }
        .interface-status {
            padding: 5px 12px;
            border-radius: 20px;
            font-size: 0.9em;
            font-weight: bold;
        }
        .status-running {
            background: #d4edda;
            color: #155724;
        }
        .status-down {
            background: #f8d7da;
            color: #721c24;
        }
        .traffic-stats {
            display: grid;
            grid-template-columns: 1fr 1fr;
            gap: 15px;
            margin-bottom: 20px;
        }
        .traffic-item {
            text-align: center;
            padding: 15px;
            border-radius: 10px;
            background: #f8f9fa;
        }
        .traffic-item.in {
            border-left: 4px solid #28a745;
        }
        .traffic-item.out {
            border-left: 4px solid #dc3545;
        }
        .traffic-label {
            font-size: 0.9em;
            color: #6c757d;
            margin-bottom: 5px;
        }
        .traffic-value {
            font-size: 1.2em;
            font-weight: bold;
            color: #2c3e50;
        }
        .traffic-total {
            display: grid;
            grid-template-columns: 1fr 1fr;
            gap: 10px;
            margin-top: 15px;
            padding-top: 15px;
            border-top: 1px solid #e9ecef;
        }
        .total-item {
            font-size: 0.85em;
            color: #6c757d;
        }
        .total-value {
            font-weight: bold;
            color: #495057;
        }
        .interface-info {
            display: flex;
            justify-content: space-between;
            font-size: 0.8em;
            color: #6c757d;
            margin-top: 10px;
        }
        .error {
            background: rgba(248, 215, 218, 0.95);
            color: #721c24;
            padding: 25px;
            border-radius: 15px;
            margin-bottom: 25px;
            box-shadow: 0 8px 32px rgba(0,0,0,0.1);
            text-align: center;
        }
        .timestamp {
            text-align: center;
            color: rgba(255, 255, 255, 0.8);
            margin-top: 30px;
            font-size: 0.9em;
        }
        .timestamp a {
            color: rgba(255, 255, 255, 0.9);
            text-decoration: none;
        }
        .timestamp a:hover {
            text-decoration: underline;
        }
        h1 {
            color: #2c3e50;
            margin-bottom: 10px;
            font-size: 2.2em;
        }
        .subtitle {
            color: #6c757d;
            font-size: 1.1em;
        }
    </style>
</head>
<body>
    <div class="container">
        {{if .Error}}
        <div class="error">
            <strong>Ошибка:</strong> {{.Error}}
        </div>
        {{else}}
        <!-- Заголовок и системная информация -->
        <div class="header">
            <h1>🚀 {{.SystemInfo.Identity}}</h1>
            <p class="subtitle">MikroTik RouterOS {{.SystemInfo.Version}}</p>
            <div class="system-info">
                <div class="info-card">
                    <h3>🖥️ Платформа</h3>
                    <div class="value">{{.SystemInfo.BoardName}}</div>
                </div>
                <div class="info-card">
                    <h3>⚡ Процессор</h3>
                    <div class="value">{{.SystemInfo.CPU}}</div>
                </div>
                <div class="info-card">
                    <h3>💾 Память</h3>
                    <div class="value">{{formatMemory .SystemInfo.MemoryTotal}}</div>
                </div>
                <div class="info-card">
                    <h3>⏱️ Время работы</h3>
                    <div class="value">{{.SystemInfo.Uptime}}</div>
                </div>
            </div>
        </div>

        <!-- Основные метрики -->
        <div class="metrics-grid">
            <div class="metric-card cpu">
                <h3>🖥️ Загрузка CPU</h3>
                <div class="metric-value">{{.CPUUsage}}</div>
            </div>
            <div class="metric-card memory">
                <h3>🧠 Использование памяти</h3>
                <div class="metric-value">{{.MemoryUsage}}</div>
            </div>
        </div>

        <!-- Интерфейсы -->
        <h2 style="color: white; margin-bottom: 20px; font-size: 1.8em;">📡 Сетевые интерфейсы</h2>
        <div class="interfaces-grid">
            {{range .Interfaces}}
            <div class="interface-card">
                <div class="interface-header">
                    <div class="interface-name">🔌 {{.Name}}</div>
                    <div class="interface-status {{if .Running}}status-running{{else}}status-down{{end}}">
                        {{if .Running}}● ВКЛЮЧЕН{{else}}● ВЫКЛЮЧЕН{{end}}
                    </div>
                </div>
                
                <div class="traffic-stats">
                    <div class="traffic-item in">
                        <div class="traffic-label">📥 ВХОДЯЩАЯ СКОРОСТЬ</div>
                        <div class="traffic-value">{{formatSpeed .RxBytes}}</div>
                    </div>
                    <div class="traffic-item out">
                        <div class="traffic-label">📤 ИСХОДЯЩАЯ СКОРОСТЬ</div>
                        <div class="traffic-value">{{formatSpeed .TxBytes}}</div>
                    </div>
                </div>

                <div class="traffic-total">
                    <div class="total-item">
                        <div>📥 Всего получено:</div>
                        <div class="total-value">{{formatBytes .RxTotal}}</div>
                    </div>
                    <div class="total-item">
                        <div>📤 Всего отправлено:</div>
                        <div class="total-value">{{formatBytes .TxTotal}}</div>
                    </div>
                </div>

                <div class="interface-info">
                    <span>Тип: {{.Type}}</span>
                    {{if .MACAddress}}<span>MAC: {{.MACAddress}}</span>{{end}}
                </div>
            </div>
            {{else}}
            <div class="error">
                Нет данных об интерфейсах
            </div>
            {{end}}
        </div>
        {{end}}
        
        <div class="timestamp">
            <em>Последнее обновление: {{.Timestamp.Format "15:04:05"}}</em> • 
            <a href="/metrics">Prometheus Metrics</a>
        </div>
    </div>
</body>
</html>`

	funcMap := template.FuncMap{
		"formatSpeed":  formatSpeed,
		"formatBytes":  formatBytes,
		"formatMemory": formatMemory,
	}

	t, err := template.New("metrics").Funcs(funcMap).Parse(tmpl)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	err = t.Execute(w, metrics)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
}

func prometheusMetricsHandler(w http.ResponseWriter, r *http.Request) {
	metrics, err := getMikrotikMetrics()
	if err != nil {
		http.Error(w, fmt.Sprintf("Ошибка получения метрик: %v", err), http.StatusInternalServerError)
		return
	}

	var output strings.Builder

	// Системные метрики
	output.WriteString("# HELP mikrotik_cpu_usage_percent CPU usage percentage\n")
	output.WriteString("# TYPE mikrotik_cpu_usage_percent gauge\n")
	cpuUsage := parsePercentage(metrics.CPUUsage)
	output.WriteString(fmt.Sprintf("mikrotik_cpu_usage_percent %.2f\n", cpuUsage))

	output.WriteString("# HELP mikrotik_memory_usage_percent Memory usage percentage\n")
	output.WriteString("# TYPE mikrotik_memory_usage_percent gauge\n")
	memoryUsage := parsePercentage(metrics.MemoryUsage)
	output.WriteString(fmt.Sprintf("mikrotik_memory_usage_percent %.2f\n", memoryUsage))

	// Метрики интерфейсов
	output.WriteString("# HELP mikrotik_interface_status Interface status (1 = running, 0 = down)\n")
	output.WriteString("# TYPE mikrotik_interface_status gauge\n")
	output.WriteString("# HELP mikrotik_interface_receive_bits_per_second Interface receive traffic in bits per second\n")
	output.WriteString("# TYPE mikrotik_interface_receive_bits_per_second gauge\n")
	output.WriteString("# HELP mikrotik_interface_transmit_bits_per_second Interface transmit traffic in bits per second\n")
	output.WriteString("# TYPE mikrotik_interface_transmit_bits_per_second gauge\n")
	output.WriteString("# HELP mikrotik_interface_receive_bytes_total Total bytes received on interface\n")
	output.WriteString("# TYPE mikrotik_interface_receive_bytes_total counter\n")
	output.WriteString("# HELP mikrotik_interface_transmit_bytes_total Total bytes transmitted on interface\n")
	output.WriteString("# TYPE mikrotik_interface_transmit_bytes_total counter\n")

	for _, iface := range metrics.Interfaces {
		rxBits := parseBytes(iface.RxBytes)
		txBits := parseBytes(iface.TxBytes)
		rxTotal := parseBytes(iface.RxTotal)
		txTotal := parseBytes(iface.TxTotal)

		// Статус интерфейса (1 = running, 0 = down)
		status := 0
		if iface.Running {
			status = 1
		}

		output.WriteString(fmt.Sprintf("mikrotik_interface_status{interface=\"%s\"} %d\n", iface.Name, status))
		output.WriteString(fmt.Sprintf("mikrotik_interface_receive_bits_per_second{interface=\"%s\"} %.0f\n", iface.Name, rxBits))
		output.WriteString(fmt.Sprintf("mikrotik_interface_transmit_bits_per_second{interface=\"%s\"} %.0f\n", iface.Name, txBits))
		output.WriteString(fmt.Sprintf("mikrotik_interface_receive_bytes_total{interface=\"%s\"} %.0f\n", iface.Name, rxTotal))
		output.WriteString(fmt.Sprintf("mikrotik_interface_transmit_bytes_total{interface=\"%s\"} %.0f\n", iface.Name, txTotal))
	}

	// Информационные метрики
	output.WriteString("# HELP mikrotik_info System information\n")
	output.WriteString("# TYPE mikrotik_info gauge\n")
	output.WriteString(fmt.Sprintf("mikrotik_info{identity=\"%s\",version=\"%s\",board=\"%s\",cpu=\"%s\"} 1\n",
		metrics.SystemInfo.Identity,
		metrics.SystemInfo.Version,
		metrics.SystemInfo.BoardName,
		metrics.SystemInfo.CPU))

	output.WriteString("# HELP mikrotik_metrics_collection_timestamp Metrics collection timestamp\n")
	output.WriteString("# TYPE mikrotik_metrics_collection_timestamp gauge\n")
	output.WriteString(fmt.Sprintf("mikrotik_metrics_collection_timestamp %d\n", metrics.Timestamp.Unix()))

	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	w.Write([]byte(output.String()))
}

func main() {
	loadConfig()

	// Проверяем доступность MikroTik при старте
	log.Printf("Проверка подключения к MikroTik %s:%s...", config.IP, config.Port)
	if !isPortOpen(config.IP, config.Port, 5*time.Second) {
		log.Printf("⚠️  Внимание: MikroTik недоступен по адресу %s:%s", config.IP, config.Port)
		log.Printf("   Проверьте:")
		log.Printf("   - IP адрес и порт")
		log.Printf("   - Доступность устройства")
		log.Printf("   - Настройки API в MikroTik (IP → Services → API)")
	} else {
		log.Printf("✅ MikroTik доступен")
	}

	http.HandleFunc("/", metricsHandler)
	http.HandleFunc("/metrics", prometheusMetricsHandler)

	port := getEnv("WEB_PORT", "8080")
	log.Printf("🚀 Сервер запущен на порту %s", port)
	log.Printf("📊 Веб-интерфейс: http://localhost:%s", port)
	log.Printf("📈 Prometheus метрики: http://localhost:%s/metrics", port)

	err := http.ListenAndServe(":"+port, nil)
	if err != nil {
		log.Fatal("Ошибка запуска сервера:", err)
	}
}
