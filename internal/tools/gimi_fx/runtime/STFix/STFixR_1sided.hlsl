// STFix R capture for character PS f3b25917d588bd33 (Layla body; one-sided, no SV_IsFrontFace; UV = TEXCOORD13.xy).
// Writes trmap R of the front-most surface (depth EQUAL against the fake depth).
Texture2D<float4> trmap : register(t69);
Texture1D<float4> IniParams : register(t120);

void main(float4 v0 : SV_Position0, float4 v1 : COLOR0, float4 v2 : TEXCOORD0, float4 v3 : TEXCOORD1,
          float4 v4 : TEXCOORD2, float4 v5 : TEXCOORD3, float4 v6 : TEXCOORD4, float4 v7 : TEXCOORD5,
          float4 v8 : TEXCOORD6, float4 v9 : TEXCOORD12, float4 v10 : TEXCOORD13, float4 v11 : TEXCOORD14,
          float4 v12 : TEXCOORD15, out float o0 : SV_Target0, out float o1 : SV_Target1)
{
    float2 uv = v10.xy;
    uint w, h; trmap.GetDimensions(w, h);
    int2 tc = int2(frac(uv) * float2(w, h));
    o0 = trmap.Load(int3(tc, 0)).x;
    o1 = (IniParams[167].x + 1) / 255.0;          // v31: capture generation tag (which merge owns this pixel)
}
