package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/bwmarrin/discordgo"
	"github.com/joho/godotenv"
	"google.golang.org/api/calendar/v3"
)

type Config struct {
	RegexPattern string
	TimeZone     string
	CalendarID   string
}

type Booking struct {
	Room  string
	Start time.Time
	End   time.Time
}

var dis *discordgo.Session
var guildConfig = map[string]*Config{}

var commands = []*discordgo.ApplicationCommand{
	{
		Name:        "add-event",
		Description: "Add event to Google Calendar",
		Options: []*discordgo.ApplicationCommandOption{
			{
				Type:        discordgo.ApplicationCommandOptionString,
				Name:        "room",
				Description: "Room number",
				Required:    true,
			},
			{
				Type:        discordgo.ApplicationCommandOptionString,
				Name:        "start",
				Description: "Format: 4:43pm",
				Required:    true,
			},
			{
				Type:        discordgo.ApplicationCommandOptionString,
				Name:        "end",
				Description: "Format: 4:43pm",
				Required:    true,
			},
			{
				Type:        discordgo.ApplicationCommandOptionString,
				Name:        "date",
				Description: "Format: October 30, 2025",
				Required:    true,
			},
		},
	},
	{
		Name:        "add-event-from-text",
		Description: "Add event to Google Calendar from raw text",
		Options: []*discordgo.ApplicationCommandOption{
			{
				Type:        discordgo.ApplicationCommandOptionString,
				Name:        "text",
				Description: "Text",
				Required:    true,
			},
		},
	},
	{
		Name:        "add-event-from-attachment",
		Description: "Add event to Google Calendar from attachment",
		Options: []*discordgo.ApplicationCommandOption{
			{
				Type:        discordgo.ApplicationCommandOptionAttachment,
				Name:        "attachment",
				Description: "Attachment",
				Required:    true,
			},
		},
	},
	{
		Name:        "parse-text",
		Description: "Get info from text using regex pattern",
		Options: []*discordgo.ApplicationCommandOption{
			{
				Type:        discordgo.ApplicationCommandOptionString,
				Name:        "text",
				Description: "For long text, use parse-attachment",
				Required:    true,
			},
		},
	},
	{
		Name:        "parse-attachment",
		Description: "Get info from attachment using regex pattern",
		Options: []*discordgo.ApplicationCommandOption{
			{
				Type:        discordgo.ApplicationCommandOptionAttachment,
				Name:        "attachment",
				Description: "For text longer than discord allows",
				Required:    true,
			},
		},
	},
	{
		Name:        "set-regex",
		Description: "Set regex pattern for parsing gibberish",
		Options: []*discordgo.ApplicationCommandOption{
			{
				Type:        discordgo.ApplicationCommandOptionString,
				Name:        "regex",
				Description: "Regex Pattern",
				Required:    true,
			},
		},
	},
	{
		Name:        "set-timezone",
		Description: "Set timezone in IANA format such as America/Toronto",
		Options: []*discordgo.ApplicationCommandOption{
			{
				Type:        discordgo.ApplicationCommandOptionString,
				Name:        "timezone",
				Description: "IANA format",
				Required:    true,
			},
		},
	},
	{
		Name:        "set-calendar",
		Description: "Set calendar id",
		Options: []*discordgo.ApplicationCommandOption{
			{
				Type:        discordgo.ApplicationCommandOptionString,
				Name:        "calendar-id",
				Description: "Google calendar id",
				Required:    true,
			},
		},
	},
}

func init() {
	godotenv.Load()
	var err error
	dis, err = discordgo.New("Bot " + os.Getenv("BOT_TOKEN"))

	if err != nil {
		log.Fatal(err)
	}

	config, err := os.Open("config.json")
	if err != nil {
		panic("Cannot open config")
	}
	defer config.Close()
	json.NewDecoder(config).Decode(&guildConfig)
}

func main() {
	err := dis.Open()
	if err != nil {
		log.Fatal(err)
	}
	defer dis.Close()

	registeredCommands := make([]*discordgo.ApplicationCommand, len(commands))
	for i, v := range commands {
		cmd, err := dis.ApplicationCommandCreate(dis.State.User.ID, "", v)
		if err != nil {
			log.Panicf("Cannot create '%v' command: %v", v.Name, err)
		}
		registeredCommands[i] = cmd
	}

	dis.AddHandler(handleInit)
	dis.AddHandler(handleCommands)

	fmt.Println("Bot online...")
	sigch := make(chan os.Signal, 1)
	signal.Notify(sigch, os.Interrupt)
	<-sigch
}

func handleInit(s *discordgo.Session, g *discordgo.GuildCreate) {
	_, ok := guildConfig[g.ID]
	if !ok {
		guildConfig[g.ID] = &Config{
			RegexPattern: `(?P<room>\w*-\w*) between (?P<start>\d{2}:\d{2}(am|pm))-(?P<end>\d{2}:\d{2}(am|pm)) on (?P<date>\w* \d{1,2}, [0-9]{4})`,
			TimeZone:     "America/Toronto",
			CalendarID:   "",
		}
	}
	config, err := os.OpenFile("config.json", os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		panic("Cannot open config")
	}
	defer config.Close()

	e := json.NewEncoder(config)
	e.SetEscapeHTML(false)
	e.Encode(guildConfig)
}

func handleCommands(s *discordgo.Session, i *discordgo.InteractionCreate) {
	data := i.ApplicationCommandData()
	switch data.Name {
	case "parse-attachment":
		id := data.GetOption("attachment").Value.(string)
		url := data.Resolved.Attachments[id].URL

		res, err := http.Get(url)
		if err != nil {
			log.Println(err)
		}
		defer res.Body.Close()

		body, _ := io.ReadAll(res.Body)
		text := string(body)

		bookings, _ := parseGibberish(text, i.GuildID)
		bookings = mergeConsecutiveBookings(bookings)

		response := "Could not identify bookings"

		if len(bookings) > 0 {
			response = formatBookings(bookings)
		}

		err = s.InteractionRespond(
			i.Interaction,
			&discordgo.InteractionResponse{
				Type: discordgo.InteractionResponseChannelMessageWithSource,
				Data: &discordgo.InteractionResponseData{
					Content: response,
				},
			},
		)

		if err != nil {
			log.Fatal(err)
		}
	case "parse-text":
		text := data.GetOption("text").Value.(string)
		bookings, _ := parseGibberish(text, i.GuildID)
		bookings = mergeConsecutiveBookings(bookings)

		response := "Could not identify bookings"

		if len(bookings) > 0 {
			response = formatBookings(bookings)
		}

		err := s.InteractionRespond(
			i.Interaction,
			&discordgo.InteractionResponse{
				Type: discordgo.InteractionResponseChannelMessageWithSource,
				Data: &discordgo.InteractionResponseData{
					Content: response,
				},
			},
		)

		if err != nil {
			log.Fatal(err)
		}
	case "add-event":
		room := data.GetOption("room").Value.(string)
		startStr := data.GetOption("start").Value.(string)
		endStr := data.GetOption("end").Value.(string)
		dateStr := data.GetOption("date").Value.(string)

		layout := "January 2, 20063:04pm"
		loc, locErr := time.LoadLocation(guildConfig[i.GuildID].TimeZone)
		start, startErr := time.ParseInLocation(layout, dateStr+startStr, loc)
		end, endErr := time.ParseInLocation(layout, dateStr+endStr, loc)

		if locErr != nil {
			log.Fatalf("Invalid set location")
		}

		event := convertToEvent(Booking{Room: room, Start: start, End: end})
		addErr := addEvents([]calendar.Event{event}, guildConfig[i.GuildID].CalendarID)

		var response strings.Builder
		if addErr != nil {
			response.WriteString(addErr.Error())
		} else if startErr != nil || endErr != nil {
			response.WriteString("Could not parse:\n")
			if startErr != nil {
				response.WriteString("start time\n")
			}
			if endErr != nil {
				response.WriteString("end time\b")
			}
		} else {
			response.WriteString("Added booking:\n")
			response.WriteString(room)
			response.WriteString("\n")
			response.WriteString(startStr)
			response.WriteString(" - ")
			response.WriteString(endStr)
			response.WriteString("\n")
			response.WriteString(dateStr)
		}

		err := s.InteractionRespond(
			i.Interaction,
			&discordgo.InteractionResponse{
				Type: discordgo.InteractionResponseChannelMessageWithSource,
				Data: &discordgo.InteractionResponseData{
					Content: response.String(),
				},
			},
		)

		if err != nil {
			log.Fatal(err)
		}
	case "add-event-from-text":
		text := data.GetOption("text").Value.(string)
		bookings, _ := parseGibberish(text, i.GuildID)
		bookings = mergeConsecutiveBookings(bookings)

		events := []calendar.Event{}
		for _, booking := range bookings {
			event := convertToEvent(booking)
			events = append(events, event)
		}

		err := addEvents(events, guildConfig[i.GuildID].CalendarID)
		var response string

		if err != nil {
			response = err.Error()
		} else if len(bookings) > 0 {
			response = "Added the following bookings:\n" + formatBookings(bookings)
		} else {
			response = "Could not identify bookings"
		}

		err = s.InteractionRespond(
			i.Interaction,
			&discordgo.InteractionResponse{
				Type: discordgo.InteractionResponseChannelMessageWithSource,
				Data: &discordgo.InteractionResponseData{
					Content: response,
				},
			},
		)

		if err != nil {
			log.Fatal(err)
		}
	case "add-event-from-attachment":
		id := data.GetOption("attachment").Value.(string)
		url := data.Resolved.Attachments[id].URL

		res, err := http.Get(url)
		if err != nil {
			log.Println(err)
		}
		defer res.Body.Close()

		body, _ := io.ReadAll(res.Body)
		text := string(body)

		bookings, _ := parseGibberish(text, i.GuildID)
		bookings = mergeConsecutiveBookings(bookings)

		events := []calendar.Event{}
		for _, booking := range bookings {
			event := convertToEvent(booking)
			events = append(events, event)
		}

		err = s.InteractionRespond(
			i.Interaction,
			&discordgo.InteractionResponse{
				Type: discordgo.InteractionResponseDeferredChannelMessageWithSource,
			},
		)

		if err != nil {
			log.Fatal(err)
		}

		err = addEvents(events, guildConfig[i.GuildID].CalendarID)
		var response string

		if err != nil {
			response = err.Error()
		} else if len(bookings) > 0 {
			response = "Added the following bookings:\n" + formatBookings(bookings)
		} else {
			response = "Could not identify bookings"
		}

		s.FollowupMessageCreate(i.Interaction, true, &discordgo.WebhookParams{
			Content: response,
		})
	case "set-regex":
		f, err := os.OpenFile("config.json", os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0600)
		if err != nil {
			log.Fatal(err)
		}
		regex := data.GetOption("regex").Value.(string)
		guildConfig[i.GuildID].RegexPattern = regex

		e := json.NewEncoder(f)
		e.SetEscapeHTML(false)
		e.Encode(guildConfig)

		err = s.InteractionRespond(
			i.Interaction,
			&discordgo.InteractionResponse{
				Type: discordgo.InteractionResponseChannelMessageWithSource,
				Data: &discordgo.InteractionResponseData{
					Content: "Regex set to: " + regex,
				},
			},
		)

		if err != nil {
			log.Fatal(err)
		}
	case "set-timezone":
		f, err := os.OpenFile("config.json", os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0600)
		if err != nil {
			log.Fatal(err)
		}

		timezone := data.GetOption("timezone").Value.(string)
		guildConfig[i.GuildID].TimeZone = timezone

		e := json.NewEncoder(f)
		e.SetEscapeHTML(false)
		e.Encode(guildConfig)

		err = s.InteractionRespond(
			i.Interaction,
			&discordgo.InteractionResponse{
				Type: discordgo.InteractionResponseChannelMessageWithSource,
				Data: &discordgo.InteractionResponseData{
					Content: "Timezone set to: " + timezone,
				},
			},
		)

		if err != nil {
			log.Fatal(err)
		}
	case "set-calendar":
		f, err := os.OpenFile("config.json", os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0600)
		if err != nil {
			log.Fatal(err)
		}

		calendarID := data.GetOption("calendar-id").Value.(string)
		guildConfig[i.GuildID].CalendarID = calendarID

		e := json.NewEncoder(f)
		e.SetEscapeHTML(false)
		e.Encode(guildConfig)

		err = s.InteractionRespond(
			i.Interaction,
			&discordgo.InteractionResponse{
				Type: discordgo.InteractionResponseChannelMessageWithSource,
				Data: &discordgo.InteractionResponseData{
					Content: "Calendar set to: " + calendarID,
				},
			},
		)

		if err != nil {
			log.Fatal(err)
		}
	}
}

func parseGibberish(txt string, guildID string) (bookings []Booking, err error) {
	r, _ := regexp.Compile(guildConfig[guildID].RegexPattern)
	matches := r.FindAllStringSubmatch(txt, -1)
	layout := "January 2, 20063:04pm"

	for _, match := range matches {
		groups := make(map[string]string)
		for i, name := range r.SubexpNames() {
			groups[name] = match[i]
		}

		loc, err := time.LoadLocation(guildConfig[guildID].TimeZone)

		if err != nil {
			return nil, errors.New("Invalid timezone")
		}

		start, err := time.ParseInLocation(layout, groups["date"]+groups["start"], loc)
		end, err := time.ParseInLocation(layout, groups["date"]+groups["end"], loc)

		if err != nil {
			return nil, errors.New("Cannot parse date, likely incorrect timezone")
		}

		bookings = append(bookings, Booking{
			Room:  groups["room"],
			Start: start,
			End:   end,
		})
	}

	return bookings, nil
}

func mergeConsecutiveBookings(bookings []Booking) (merged []Booking) {
	if len(bookings) == 0 {
		return nil
	}

	sort.Slice(bookings, func(i, j int) bool {
		return bookings[i].Start.Before(bookings[j].Start)
	})

	last := bookings[0]

	for _, curr := range bookings[1:] {
		if last.Room == curr.Room && last.End.Equal(curr.Start) && last.End.Before(curr.End) {
			last.End = curr.End
			continue
		}
		merged = append(merged, last)
		last = curr
	}

	return append(merged, last)
}

func convertToEvent(booking Booking) calendar.Event {
	return calendar.Event{
		Summary: booking.Room,
		Start: &calendar.EventDateTime{
			DateTime: booking.Start.Format(time.RFC3339),
		},
		End: &calendar.EventDateTime{
			DateTime: booking.End.Format(time.RFC3339),
		},
	}
}

func formatBookings(bookings []Booking) string {
	var sb strings.Builder
	for _, booking := range bookings {
		sb.WriteString(booking.Room)
		sb.WriteString("\n")
		sb.WriteString(booking.Start.Format("3:04pm"))
		sb.WriteString(" - ")
		sb.WriteString(booking.End.Format("3:04pm"))
		sb.WriteString("\n")
		sb.WriteString(booking.Start.Format("January 2, 2006"))
		sb.WriteString("\n")
	}
	return sb.String()
}
