package main

import (
	"context"
	"io/ioutil"
	"os"
	"os/signal"
	"reflect"
	"time"

	"github.com/golang/protobuf/proto"
	"github.com/paralin/go-dota2"
	"github.com/paralin/go-dota2/protocol"
	steam "github.com/paralin/go-steam"
	"github.com/paralin/go-steam/protocol/steamlang"
	"github.com/paralin/go-steam/steamid"
	"github.com/sirupsen/logrus"
)

// trySetSentry intenta asignar por reflexión el []byte leído a cualquier campo plausible del LogOnDetails
func trySetSentry(login interface{}, b []byte, logger *logrus.Logger) {
	if b == nil || len(b) == 0 {
		return
	}
	v := reflect.ValueOf(login)
	if v.Kind() != reflect.Ptr || v.IsNil() {
		return
	}
	v = v.Elem()
	if v.Kind() != reflect.Struct {
		return
	}
	candidates := []string{"SentryFile", "SentryFileHash", "Sentry"}
	valB := reflect.ValueOf(b)
	for _, name := range candidates {
		f := v.FieldByName(name)
		if !f.IsValid() || !f.CanSet() {
			continue
		}
		if valB.Type().AssignableTo(f.Type()) {
			f.Set(valB)
			logger.Debugf("Asignado sentry a campo %s (assignable)", name)
			return
		}
		if valB.Type().ConvertibleTo(f.Type()) {
			f.Set(valB.Convert(f.Type()))
			logger.Debugf("Asignado sentry a campo %s (convertible)", name)
			return
		}
		if f.Kind() == reflect.Ptr && f.Type().Elem().Kind() == reflect.Uint8 {
			newv := reflect.New(f.Type().Elem())
			newv.Elem().SetBytes(b)
			f.Set(newv)
			logger.Debugf("Asignado sentry a campo %s (puntero slice)", name)
			return
		}
	}
	logger.Debug("No se encontró campo válido para sentry en LoginDetails (ok si tu versión no lo usa)")
}

func waitForGCReady(dota *dota2.Dota2, logger *logrus.Logger) bool {
	logger.Info("⏳ Verificando si la GC de Dota 2 está lista...")

	// Aumentamos el tiempo de espera a 60 segundos
	maxRetries := 30
	retryDelay := 2 * time.Second

	// Intentar inicializar la GC con SayHello
	logger.Info("📡 Enviando saludo inicial a la GC...")
	dota.SayHello()

	for i := 0; i < maxRetries; i++ {
		logger.Debugf("Intento %d/%d para verificar estado de la GC...", i+1, maxRetries)

		// Intentar una operación simple para verificar si la GC está lista
		_, err := dota.RequestNotifications(context.Background())
		if err == nil {
			logger.Info("✅ ¡La GC de Dota 2 está lista para operar!")
			return true
		}

		// Verificar si el error es específicamente por que la GC no está lista
		if err.Error() == "the dota client is not ready to accept requests yet, or has just become unready" {
			logger.Debugf("⚠️  La GC aún no está lista. Reintentando en %v...", retryDelay)
		} else {
			logger.Warnf("⚠️  Error al verificar estado de la GC: %v", err)
		}

		time.Sleep(retryDelay)

		// Cada 10 segundos, volvemos a enviar el saludo
		if (i+1)%5 == 0 {
			logger.Info("📡 Reenviando saludo a la GC para mantener la conexión...")
			dota.SayHello()
		}
	}

	logger.Error("❌ La GC de Dota 2 no se inicializó después de varios intentos")
	return false
}

func main() {
	// --- CONFIG ---
	steamUser := "vafasca"
	steamPass := "201309904"
	targetSteam64 := uint64(76561198212770940)

	logger := logrus.New()
	logger.SetLevel(logrus.DebugLevel)

	// --- STEAM client ---
	client := steam.NewClient()
	client.Connect()

	events := client.Events()

	// LogOn details
	login := new(steam.LogOnDetails)
	login.Username = steamUser
	login.Password = steamPass

	// cargar sentry si existe
	if b, err := ioutil.ReadFile("sentry"); err == nil && len(b) > 0 {
		trySetSentry(login, b, logger)
	}

	// Canal para confirmar login
	loggedCh := make(chan struct{})

	// procesar eventos
	go func() {
		for ev := range events {
			switch e := ev.(type) {
			case *steam.ConnectedEvent:
				logger.Info("✅ Connected to Steam - logging on")
				client.Auth.LogOn(login)

			case *steam.MachineAuthUpdateEvent:
				_ = ioutil.WriteFile("sentry", e.Hash, 0600)
				logger.Info("🛡️  Saved sentry file from MachineAuthUpdateEvent")

			case *steam.LoggedOnEvent:
				logger.Infof("🟢 Logged on as: %s", e.ClientSteamId.String())
				if client.Social != nil {
					client.Social.SetPersonaState(steamlang.EPersonaState_Online)
				}
				close(loggedCh)

			case *steam.LoggedOffEvent:
				logger.Warnf("🔴 Logged off: %v", e.Result)

			case error:
				logger.Errorf("❌ Steam error: %v", e)
			default:
				// Para debugging
				logger.Debugf(" steam event: %T", ev)
			}
		}
	}()

	// esperar confirmación del logon con timeout
	logger.Info("⏳ Esperando LoggedOnEvent (15s)...")
	select {
	case <-loggedCh:
		logger.Info("✅ Logon confirmado")
	case <-time.After(15 * time.Second):
		logger.Fatal("❌ Timeout esperando LoggedOnEvent - abortando")
	}

	// --- DOTA handler ---
	dota := dota2.New(client, logger)

	// Activar modo Dota 2
	logger.Info("🎮 Activando modo Dota 2...")
	dota.SetPlaying(true)

	// Esperar un poco antes de intentar inicializar la GC
	logger.Info("⏳ Esperando 5 segundos para estabilizar la conexión...")
	time.Sleep(5 * time.Second)

	// Esperar a que la GC esté REALMENTE lista
	if !waitForGCReady(dota, logger) {
		// Intento final: reiniciar la conexión con la GC
		logger.Warn("⚠️  Intento final: reiniciando conexión con la GC...")
		dota.SetPlaying(false)
		time.Sleep(2 * time.Second)
		dota.SetPlaying(true)
		time.Sleep(5 * time.Second)

		if !waitForGCReady(dota, logger) {
			logger.Fatal("❌ No se puede continuar sin que la GC esté lista. Verifica que tu cuenta no esté limitada (requiere $5 en billetera de Steam).")
		}
	}

	// --- Configuración del lobby ---
	gameName := "Bot-Lobby-Prueba-" + time.Now().Format("150405")
	gameMode := uint32(2)       // Captain's Mode
	serverRegion := uint32(139) // Americas
	allowSpectating := true

	lobbyDetails := &protocol.CMsgPracticeLobbySetDetails{
		GameName:        proto.String(gameName),
		GameMode:        proto.Uint32(gameMode),
		ServerRegion:    proto.Uint32(serverRegion),
		AllowSpectating: proto.Bool(allowSpectating),
	}

	// --- Crear lobby de práctica ---
	logger.Info("🚀 Creando lobby de práctica (Captain's Mode, región Americas)...")
	// EN TU VERSIÓN, EL MÉTODO CORRECTO ES CreateLobby
	dota.CreateLobby(lobbyDetails)

	logger.Info("📤 Solicitud de creación de lobby enviada...")

	// Esperar a que la GC procese la solicitud
	logger.Info("⏳ Esperando confirmación de creación del lobby (15s)...")
	time.Sleep(15 * time.Second)

	// --- INVITAR AL JUGADOR ---
	targetSID := steamid.SteamId(targetSteam64)
	logger.Infof("📨 Invitando a SteamID64: %s", targetSID.String())
	dota.InviteLobbyMember(targetSID)

	logger.Info("✅ ¡Invitación enviada!")

	// Mantener el proceso activo para recibir eventos
	logger.Info("ℹ️  El bot está funcionando. Manteniendo conexión activa...")
	logger.Info("🛑 Presiona Ctrl+C para salir.")

	// Mantener el programa activo hasta que se presione Ctrl+C
	signalChan := make(chan os.Signal, 1)
	signal.Notify(signalChan, os.Interrupt)
	<-signalChan

	logger.Info("👋 Saliendo. ¡Hasta la próxima!")
}
