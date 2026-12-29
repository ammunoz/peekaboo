extends Control

# Optional, replaceable first-run consent UI. Built entirely in code so no
# scene file is required. Games own the wording, prompts and store forms; this
# is only a starting point that can be restyled via the exported properties or
# replaced with the game's own screen.
#
# Usage:
#   var panel = preload("res://addons/peekaboo/ui/consent.gd").new()
#   add_child(panel)
#   panel.finished.connect(func(): panel.queue_free())

signal finished()

const LiveOps = preload("res://addons/peekaboo/live_ops.gd")

@export var title_text := "Help improve this game?"
@export var body_text := "You can change these choices at any time in settings."
@export var diagnostics_label := "Send crash and performance reports"
@export var analytics_label := "Send gameplay analytics"
@export var accept_text := "Save choices"
@export var decline_text := "Turn both off"
@export var accent_color := Color(0.36, 0.62, 0.98)
@export var panel_bg := Color(0.11, 0.12, 0.15, 0.96)
@export var text_color := Color(0.94, 0.95, 0.97)

var diagnostics_check: CheckBox
var analytics_check: CheckBox
var _built := false

func _ready() -> void:
	_build()

func _build() -> void:
	if _built:
		return
	_built = true
	set_anchors_preset(Control.PRESET_FULL_RECT)
	var center := CenterContainer.new()
	center.set_anchors_preset(Control.PRESET_FULL_RECT)
	add_child(center)
	var panel := PanelContainer.new()
	var style := StyleBoxFlat.new()
	style.bg_color = panel_bg
	style.corner_radius_top_left = 10
	style.corner_radius_top_right = 10
	style.corner_radius_bottom_left = 10
	style.corner_radius_bottom_right = 10
	style.content_margin_left = 24
	style.content_margin_right = 24
	style.content_margin_top = 20
	style.content_margin_bottom = 20
	panel.add_theme_stylebox_override("panel", style)
	center.add_child(panel)
	var box := VBoxContainer.new()
	box.custom_minimum_size = Vector2(380, 0)
	box.add_theme_constant_override("separation", 12)
	panel.add_child(box)

	var title := Label.new()
	title.text = title_text
	title.add_theme_font_size_override("font_size", 22)
	title.add_theme_color_override("font_color", text_color)
	box.add_child(title)

	var body := Label.new()
	body.text = body_text
	body.autowrap_mode = TextServer.AUTOWRAP_WORD_SMART
	body.add_theme_color_override("font_color", text_color)
	box.add_child(body)

	diagnostics_check = CheckBox.new()
	diagnostics_check.text = diagnostics_label
	diagnostics_check.button_pressed = true
	box.add_child(diagnostics_check)

	analytics_check = CheckBox.new()
	analytics_check.text = analytics_label
	analytics_check.button_pressed = false
	box.add_child(analytics_check)

	if LiveOps.node() != null:
		var st: Dictionary = LiveOps.status()
		var consent = st.get("consent", {})
		if typeof(consent) == TYPE_DICTIONARY:
			diagnostics_check.button_pressed = bool(consent.get("diagnostics", true))
			analytics_check.button_pressed = bool(consent.get("analytics", false))

	var row := HBoxContainer.new()
	row.add_theme_constant_override("separation", 8)
	box.add_child(row)
	var save_btn := Button.new()
	save_btn.text = accept_text
	save_btn.add_theme_color_override("font_color", accent_color)
	save_btn.pressed.connect(_on_save)
	row.add_child(save_btn)
	var off_btn := Button.new()
	off_btn.text = decline_text
	off_btn.pressed.connect(_on_decline)
	row.add_child(off_btn)

func _on_save() -> void:
	LiveOps.submit_first_run_consent(diagnostics_check.button_pressed, analytics_check.button_pressed)
	finished.emit()

func _on_decline() -> void:
	diagnostics_check.button_pressed = false
	analytics_check.button_pressed = false
	LiveOps.submit_first_run_consent(false, false)
	finished.emit()
